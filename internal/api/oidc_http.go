// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HandleConfig exposes public OIDC configuration metadata for the login UI.
func (p *OIDCProvider) HandleConfig(w http.ResponseWriter, _ *http.Request) {
	enabled := p.Enabled()
	displayName := defaultOIDCDisplayName
	if p != nil && p.cfg.DisplayName != "" {
		displayName = p.cfg.DisplayName
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":       enabled,
		"provider_name": displayName,
		"login_url":     defaultOIDCLoginURL,
	})
}

// HandleLogin initiates the OIDC Authorization Code + PKCE (S256) flow with
// browser-bound login-CSRF state cookie protection.
func (p *OIDCProvider) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !p.Enabled() {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "oidc_disabled", "OIDC authentication is not configured")
		return
	}

	doc, err := p.getDiscovery(r.Context())
	if err != nil {
		p.logger.Error("oidc discovery failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_discovery_failed", "failed to load OIDC discovery metadata")
		return
	}

	state, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC state")
		return
	}
	codeVerifier, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate PKCE verifier")
		return
	}
	nonce, err := randomURLToken(16)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC nonce")
		return
	}
	cookieBinding, err := randomURLToken(32)
	if err != nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to generate OIDC state binding")
		return
	}

	rawReturnTo := r.URL.Query().Get("returnTo")
	if strings.TrimSpace(rawReturnTo) == "" {
		rawReturnTo = r.URL.Query().Get("return_to")
	}
	returnTo := sanitizeOIDCReturnTo(rawReturnTo)

	if err := p.storeState(r.Context(), state, oidcAuthState{
		codeVerifier:  codeVerifier,
		nonce:         nonce,
		cookieBinding: cookieBinding,
		returnTo:      returnTo,
		expiresAt:     p.nowFn().Add(p.stateTTL),
	}); err != nil {
		p.logger.Error("oidc persist state failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to store OIDC login state")
		return
	}

	authURL, err := p.validateEndpointURL(doc.AuthorizationEndpoint, "authorization_endpoint")
	if err != nil {
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_invalid_metadata", "invalid OIDC authorization endpoint")
		return
	}

	cookieName, cookiePath, secureCookie, sameSite := p.stateCookieConfig(r)
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    cookieBinding,
		Path:     cookiePath,
		MaxAge:   int(p.stateTTL.Seconds()),
		Expires:  p.nowFn().Add(p.stateTTL),
		HttpOnly: true,
		Secure:   secureCookie,
		SameSite: sameSite,
	})

	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.cfg.ClientID)
	q.Set("redirect_uri", p.cfg.RedirectURL)
	q.Set("scope", p.cfg.Scopes)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", pkceS256Challenge(codeVerifier))
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (p *OIDCProvider) requestIsHTTPS(r *http.Request) bool {
	if p.isHTTPS != nil {
		return p.isHTTPS(r)
	}
	return r != nil && r.TLS != nil
}

func (p *OIDCProvider) stateCookieConfig(r *http.Request) (name, path string, secure bool, sameSite http.SameSite) {
	sameSite = http.SameSiteLaxMode
	secure = !p.cfg.AllowInsecureCookies
	if p.cfg.AllowFormPost {
		sameSite = http.SameSiteNoneMode
		secure = true
	}
	if secure && p.requestIsHTTPS(r) {
		return HostOIDCStateCookieName, "/", true, sameSite
	}
	return OIDCStateCookieName, "/api/v1/auth/oidc", secure, sameSite
}

func (p *OIDCProvider) clearOIDCStateCookie(w http.ResponseWriter, r *http.Request) {
	_, _, clearSecure, clearSameSite := p.stateCookieConfig(r)
	if clearSecure && p.requestIsHTTPS(r) {
		// #nosec G124 -- Secure is true and SameSite is always Lax or None (set by stateCookieConfig)
		http.SetCookie(w, &http.Cookie{
			Name:     HostOIDCStateCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			Expires:  time.Unix(0, 0).UTC(),
			HttpOnly: true,
			Secure:   true,
			SameSite: clearSameSite,
		})
	}
	// #nosec G124 -- Secure defaults to true and is disabled only via explicit AllowInsecureCookies
	http.SetCookie(w, &http.Cookie{
		Name:     OIDCStateCookieName,
		Value:    "",
		Path:     "/api/v1/auth/oidc",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   clearSecure,
		SameSite: clearSameSite,
	})
}

// HandleCallback validates browser-bound state, exchanges the authorization code with PKCE,
// verifies the ID token JWT, auto-provisions/updates the OIDC user (without overwriting local
// password accounts), audits OIDC_LOGIN, and sets an HttpOnly session cookie.
func (p *OIDCProvider) HandleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !p.Enabled() {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "oidc_disabled", "OIDC authentication is not configured")
		return
	}
	if p.store == nil || p.auth == nil {
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "OIDC provider dependencies not initialized")
		return
	}

	params := r.URL.Query()
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxOIDCCallbackBody)
		if err := r.ParseForm(); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeProblemReq(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "OIDC callback body too large")
				return
			}
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_form", "invalid OIDC callback form payload")
			return
		}
		params = r.PostForm
	}

	if errCode := sanitizeOIDCErrorCode(params.Get("error")); errCode != "" {
		p.clearOIDCStateCookie(w, r)
		writeProblemReq(w, r, http.StatusUnauthorized, "oidc_provider_error", fmt.Sprintf("OIDC provider error: %s", errCode))
		return
	}

	state := strings.TrimSpace(params.Get("state"))
	code := strings.TrimSpace(params.Get("code"))
	if state == "" || code == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", "missing required OIDC state or code parameter")
		return
	}

	// Clear the single-use OIDC state binding cookie only after verifying state/code presence.
	p.clearOIDCStateCookie(w, r)

	wantCookieName, _, _, _ := p.stateCookieConfig(r)
	stateCookie, cookieErr := r.Cookie(wantCookieName)
	if cookieErr != nil || strings.TrimSpace(stateCookie.Value) == "" {
		writeProblemReq(w, r, http.StatusBadRequest, "oidc_csrf", "missing OIDC state binding cookie")
		return
	}

	stateEntry, ok, err := p.consumeState(r.Context(), state)
	if err != nil {
		p.logger.Error("oidc consume state failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to validate OIDC state")
		return
	}
	if !ok {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_state", "invalid or expired OIDC state")
		return
	}
	if subtle.ConstantTimeCompare([]byte(stateCookie.Value), []byte(stateEntry.cookieBinding)) != 1 {
		writeProblemReq(w, r, http.StatusBadRequest, "oidc_csrf", "OIDC login state binding mismatch")
		return
	}

	doc, err := p.getDiscovery(r.Context())
	if err != nil {
		p.logger.Error("oidc discovery failed during callback", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusBadGateway, "oidc_discovery_failed", "failed to load OIDC discovery metadata")
		return
	}

	tokResp, err := p.exchangeCode(r.Context(), doc.TokenEndpoint, code, stateEntry.codeVerifier)
	if err != nil {
		p.logger.Warn("oidc code exchange failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusUnauthorized, "oidc_exchange_failed", "OIDC token exchange failed")
		return
	}

	claims, err := p.verifyIDToken(r.Context(), doc, tokResp.IDToken, stateEntry.nonce)
	if err != nil {
		p.logger.Warn("oidc id_token verification failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_id_token", "invalid OIDC ID token")
		return
	}

	username := extractOIDCUsername(claims)
	if username == "" {
		writeProblemReq(w, r, http.StatusUnauthorized, "invalid_id_token", "OIDC ID token missing user identifier")
		return
	}
	displayName := extractOIDCDisplayName(claims, username)
	groups := claims.Groups
	if len(groups) == 0 && len(claims.Roles) > 0 {
		groups = claims.Roles
	}
	needsGroupLookup := len(p.cfg.AdminGroups) > 0 || len(p.cfg.OperatorGroups) > 0
	if needsGroupLookup && len(groups) == 0 && strings.TrimSpace(doc.UserInfoEndpoint) != "" && strings.TrimSpace(tokResp.AccessToken) != "" {
		if uiGroups, uiErr := p.fetchUserInfoGroups(r.Context(), doc.UserInfoEndpoint, tokResp.AccessToken, claims.Sub); uiErr != nil {
			if errors.Is(uiErr, errOIDCSubjectMismatch) {
				p.logger.Warn("oidc userinfo subject mismatch", "request_id", RequestIDFromContext(r.Context()), "err", uiErr)
				writeProblemReq(w, r, http.StatusUnauthorized, "oidc_subject_mismatch", "OIDC userinfo subject does not match ID token")
				return
			}
			p.logger.Warn("oidc userinfo lookup failed", "request_id", RequestIDFromContext(r.Context()), "err", uiErr)
			writeProblemReq(w, r, http.StatusBadGateway, "oidc_userinfo_failed", "failed to fetch OIDC userinfo")
			return
		} else {
			groups = uiGroups
		}
	}
	role := p.mapGroupsToRole(groups)

	user, err := p.provisionOrUpdateUser(r.Context(), claims.Iss, claims.Sub, username, displayName, role)
	if err != nil {
		if errors.Is(err, errOIDCAccountConflict) || isConflictErr(err) {
			p.logger.Warn("oidc account conflict blocked", "request_id", RequestIDFromContext(r.Context()), "username", username, "sub", claims.Sub)
			writeProblemReq(w, r, http.StatusConflict, "oidc_account_conflict", "cannot link OIDC login to conflicting account")
			return
		}
		p.logger.Error("oidc user provisioning failed", "request_id", RequestIDFromContext(r.Context()), "username", username, "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to provision OIDC user")
		return
	}

	var tokenVer int64
	if p.tokenVersionReader != nil {
		v, vErr := p.tokenVersionReader.GetUserTokenVersion(r.Context(), user.ID)
		if vErr != nil {
			p.logger.Error("oidc token version lookup failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "err", vErr)
			writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to read user session state")
			return
		}
		tokenVer = v
	}
	sessionToken, exp, err := p.auth.IssueTokenWithVersion(user, tokenVer)
	if err != nil {
		p.logger.Error("oidc issue session token failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "failed to issue session token")
		return
	}

	if p.audit != nil {
		if auditErr := p.audit.AppendAudit(r.Context(), user.Username, "OIDC_LOGIN", user.Username, mustJSON(map[string]any{
			"provider": p.cfg.DisplayName,
			"role":     user.Role,
			"groups":   nonNilSlice([]string(groups)),
			"sub":      claims.Sub,
		})); auditErr != nil {
			p.logger.Warn("oidc audit log append failed", "request_id", RequestIDFromContext(r.Context()), "username", user.Username, "err", auditErr)
		}
	}

	// Deliver session via HttpOnly cookie rather than URL fragment.
	isHTTPS := r.TLS != nil
	if p.isHTTPS != nil {
		isHTTPS = p.isHTTPS(r)
	}
	setSessionCookieForRequest(w, sessionToken, exp, p.cfg.AllowInsecureCookies, isHTTPS)

	if wantsJSONResponse(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"token":      sessionToken,
			"expires_at": exp,
			"user": map[string]any{
				"id":           user.ID,
				"username":     user.Username,
				"role":         user.Role,
				"display_name": user.DisplayName,
			},
		})
		return
	}

	http.Redirect(w, r, sanitizeOIDCReturnTo(stateEntry.returnTo), http.StatusFound)
}

func wantsJSONResponse(r *http.Request) bool {
	return acceptHeaderWantsJSON(r.Header.Values("Accept"))
}

func (p *OIDCProvider) getDiscovery(ctx context.Context) (*oidcDiscoveryDoc, error) {
	if _, err := p.validateEndpointURL(p.cfg.IssuerURL, "issuer_url"); err != nil {
		return nil, err
	}
	now := p.nowFn()
	p.cacheMu.RLock()
	if p.discovery != nil && now.Before(p.discoveryExp) {
		doc := *p.discovery
		p.cacheMu.RUnlock()
		return &doc, nil
	}
	p.cacheMu.RUnlock()

	res, err := doSingleflight(ctx, &p.discoverySF, "discovery", func(sfCtx context.Context) (*oidcDiscoveryDoc, error) {
		nowInner := p.nowFn()
		p.cacheMu.RLock()
		if p.discovery != nil && nowInner.Before(p.discoveryExp) {
			doc := *p.discovery
			p.cacheMu.RUnlock()
			return &doc, nil
		}
		p.cacheMu.RUnlock()

		discoveryURL := strings.TrimRight(p.cfg.IssuerURL, "/") + "/.well-known/openid-configuration"
		req, reqErr := http.NewRequestWithContext(sfCtx, http.MethodGet, discoveryURL, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("build discovery request: %w", reqErr)
		}
		req.Header.Set("Accept", "application/json")

		resp, doErr := p.httpClient.Do(req)
		if doErr != nil {
			return nil, fmt.Errorf("fetch discovery: %w", doErr)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("discovery returned HTTP %d", resp.StatusCode)
		}

		var doc oidcDiscoveryDoc
		if decErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); decErr != nil {
			return nil, fmt.Errorf("decode discovery document: %w", decErr)
		}
		if doc.Issuer == "" || doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
			return nil, errors.New("discovery document missing required endpoints")
		}
		if strings.TrimRight(strings.TrimSpace(doc.Issuer), "/") != p.cfg.IssuerURL {
			return nil, fmt.Errorf("discovery issuer %q does not match configured issuer %q", doc.Issuer, p.cfg.IssuerURL)
		}
		if _, vErr := p.validateEndpointURL(doc.AuthorizationEndpoint, "authorization_endpoint"); vErr != nil {
			return nil, vErr
		}
		if _, vErr := p.validateEndpointURL(doc.TokenEndpoint, "token_endpoint"); vErr != nil {
			return nil, vErr
		}
		if strings.TrimSpace(doc.JWKSURI) != "" {
			if _, vErr := p.validateEndpointURL(doc.JWKSURI, "jwks_uri"); vErr != nil {
				return nil, vErr
			}
		}
		if strings.TrimSpace(doc.UserInfoEndpoint) != "" {
			if _, vErr := p.validateEndpointURL(doc.UserInfoEndpoint, "userinfo_endpoint"); vErr != nil {
				return nil, vErr
			}
		}

		p.cacheMu.Lock()
		p.discovery = &doc
		p.discoveryExp = nowInner.Add(p.discoveryTTL)
		p.cacheMu.Unlock()

		cp := doc
		return &cp, nil
	})
	if err != nil {
		return nil, err
	}
	cp := *res
	return &cp, nil
}

func (p *OIDCProvider) getJWKS(ctx context.Context, jwksURI string, forceRefresh bool) (*oidcJWKS, error) {
	if strings.TrimSpace(jwksURI) == "" {
		return nil, errors.New("OIDC discovery document missing jwks_uri")
	}
	if _, err := p.validateEndpointURL(jwksURI, "jwks_uri"); err != nil {
		return nil, err
	}
	now := p.nowFn()
	p.cacheMu.RLock()
	if p.jwks != nil && p.jwksURI == jwksURI {
		if (!forceRefresh && now.Before(p.jwksExp)) || (forceRefresh && !p.lastJWKSFetch.IsZero() && now.Sub(p.lastJWKSFetch) < minForcedJWKSRefresh) {
			keysCopy := append([]oidcJWK(nil), p.jwks.Keys...)
			p.cacheMu.RUnlock()
			return &oidcJWKS{Keys: keysCopy}, nil
		}
	}
	p.cacheMu.RUnlock()

	res, err := doSingleflight(ctx, &p.jwksSF, jwksURI, func(sfCtx context.Context) (*oidcJWKS, error) {
		nowInner := p.nowFn()
		p.cacheMu.RLock()
		if p.jwks != nil && p.jwksURI == jwksURI {
			if (!forceRefresh && nowInner.Before(p.jwksExp)) || (forceRefresh && !p.lastJWKSFetch.IsZero() && nowInner.Sub(p.lastJWKSFetch) < minForcedJWKSRefresh) {
				keysCopy := append([]oidcJWK(nil), p.jwks.Keys...)
				p.cacheMu.RUnlock()
				return &oidcJWKS{Keys: keysCopy}, nil
			}
		}
		p.cacheMu.RUnlock()

		req, reqErr := http.NewRequestWithContext(sfCtx, http.MethodGet, jwksURI, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("build jwks request: %w", reqErr)
		}
		req.Header.Set("Accept", "application/json")

		resp, doErr := p.httpClient.Do(req)
		if doErr != nil {
			return nil, fmt.Errorf("fetch jwks: %w", doErr)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("jwks endpoint returned HTTP %d", resp.StatusCode)
		}

		var jwks oidcJWKS
		if decErr := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&jwks); decErr != nil {
			return nil, fmt.Errorf("decode jwks: %w", decErr)
		}

		p.cacheMu.Lock()
		p.jwks = &oidcJWKS{Keys: append([]oidcJWK(nil), jwks.Keys...)}
		p.jwksURI = jwksURI
		p.jwksExp = nowInner.Add(p.jwksTTL)
		p.lastJWKSFetch = nowInner
		p.cacheMu.Unlock()

		return &oidcJWKS{Keys: append([]oidcJWK(nil), jwks.Keys...)}, nil
	})
	if err != nil {
		return nil, err
	}
	return &oidcJWKS{Keys: append([]oidcJWK(nil), res.Keys...)}, nil
}

func (p *OIDCProvider) fetchUserInfoGroups(ctx context.Context, userInfoEndpoint, accessToken, expectedSub string) ([]string, error) {
	if _, err := p.validateEndpointURL(userInfoEndpoint, "userinfo_endpoint"); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build userinfo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch userinfo: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo endpoint returned HTTP %d", resp.StatusCode)
	}
	var ui struct {
		Sub    string         `json:"sub"`
		Groups oidcStringList `json:"groups"`
		Roles  oidcStringList `json:"roles"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ui); err != nil {
		return nil, fmt.Errorf("decode userinfo response: %w", err)
	}
	if expectedSub != "" && (ui.Sub == "" || subtle.ConstantTimeCompare([]byte(ui.Sub), []byte(expectedSub)) != 1) {
		return nil, errOIDCSubjectMismatch
	}
	if len(ui.Groups) > 0 {
		return []string(ui.Groups), nil
	}
	if len(ui.Roles) > 0 {
		return []string(ui.Roles), nil
	}
	return nil, nil
}

func (p *OIDCProvider) exchangeCode(ctx context.Context, tokenEndpoint, code, codeVerifier string) (*oidcTokenResponse, error) {
	tokResp, status, oauthErr, err := p.doTokenExchange(ctx, tokenEndpoint, code, codeVerifier, false)
	if err == nil {
		return tokResp, nil
	}
	if p.cfg.ClientSecret != "" && shouldFallbackToBasicAuth(status, oauthErr) {
		if basicResp, _, _, basicErr := p.doTokenExchange(ctx, tokenEndpoint, code, codeVerifier, true); basicErr == nil {
			return basicResp, nil
		}
	}
	return nil, err
}

func (p *OIDCProvider) doTokenExchange(ctx context.Context, tokenEndpoint, code, codeVerifier string, useBasicAuth bool) (*oidcTokenResponse, int, string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", p.cfg.RedirectURL)
	form.Set("code_verifier", codeVerifier)
	if !useBasicAuth {
		form.Set("client_id", p.cfg.ClientID)
		if p.cfg.ClientSecret != "" {
			form.Set("client_secret", p.cfg.ClientSecret)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, "", fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if useBasicAuth {
		req.SetBasicAuth(rfc3986QueryEscape(p.cfg.ClientID), rfc3986QueryEscape(p.cfg.ClientSecret))
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, 0, "", fmt.Errorf("request token endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, "", fmt.Errorf("read token response: %w", err)
	}

	var tokResp oidcTokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		if resp.StatusCode != http.StatusOK {
			return nil, resp.StatusCode, "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
		}
		return nil, resp.StatusCode, "", fmt.Errorf("decode token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if tokResp.Error != "" {
			if tokResp.ErrorDesc != "" {
				return nil, resp.StatusCode, tokResp.Error, fmt.Errorf("%s: %s", tokResp.Error, tokResp.ErrorDesc)
			}
			return nil, resp.StatusCode, tokResp.Error, errors.New(tokResp.Error)
		}
		return nil, resp.StatusCode, "", fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}
	if strings.TrimSpace(tokResp.IDToken) == "" {
		return nil, resp.StatusCode, "", errors.New("token response missing id_token")
	}
	return &tokResp, resp.StatusCode, "", nil
}
