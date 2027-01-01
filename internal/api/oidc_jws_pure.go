// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserInfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	IDToken     string `json:"id_token"`
	ExpiresIn   int64  `json:"expires_in"`
	Error       string `json:"error"`
	ErrorDesc   string `json:"error_description"`
}

type oidcJWTHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type oidcStringList []string

func (l *oidcStringList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*l = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var arr []string
		if err := json.Unmarshal(data, &arr); err != nil {
			return err
		}
		*l = arr
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err != nil {
		return err
	}
	if single != "" {
		*l = []string{single}
	}
	return nil
}

type oidcIDTokenClaims struct {
	Iss               string         `json:"iss"`
	Sub               string         `json:"sub"`
	Aud               oidcStringList `json:"aud"`
	Azp               string         `json:"azp"`
	Exp               int64          `json:"exp"`
	Nbf               int64          `json:"nbf"`
	Iat               int64          `json:"iat"`
	Nonce             string         `json:"nonce"`
	PreferredUsername string         `json:"preferred_username"`
	Email             string         `json:"email"`
	Name              string         `json:"name"`
	GivenName         string         `json:"given_name"`
	FamilyName        string         `json:"family_name"`
	Groups            oidcStringList `json:"groups"`
	Roles             oidcStringList `json:"roles"`
}

func validateOIDCEndpointURL(raw, field string, allowInsecureHTTP bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid OIDC %s URL", field)
	}
	scheme := strings.ToLower(u.Scheme)
	if !allowInsecureHTTP {
		if scheme != "https" {
			return nil, fmt.Errorf("OIDC %s must use https://", field)
		}
	} else if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("OIDC %s must use http:// or https://", field)
	}
	return u, nil
}

func rfc3986QueryEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func encodeOIDCCookieBinding(binding, returnTo string) string {
	safe := sanitizeOIDCReturnTo(returnTo)
	if safe == "/" {
		return binding
	}
	return binding + "." + base64.RawURLEncoding.EncodeToString([]byte(safe))
}

func decodeOIDCCookieBinding(stored string) (binding, returnTo string) {
	b, enc, hasReturnTo := strings.Cut(stored, ".")
	if !hasReturnTo || enc == "" {
		return b, "/"
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return b, "/"
	}
	return b, sanitizeOIDCReturnTo(string(raw))
}

func sanitizeOIDCReturnTo(raw string) string {
	const maxReturnToLen = 512
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxReturnToLen {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, `/\`) || strings.ContainsRune(trimmed, '\\') {
		return "/"
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "/"
		}
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	p := u.Path
	if p == "/login" || strings.HasPrefix(p, "/login/") || p == "/api" || strings.HasPrefix(p, "/api/") {
		return "/"
	}
	return trimmed
}

func shouldFallbackToBasicAuth(status int, oauthErr string) bool {
	if status == 401 || status == 400 {
		switch strings.ToLower(strings.TrimSpace(oauthErr)) {
		case "", "invalid_client", "unauthorized_client", "invalid_request":
			return true
		}
	}
	return false
}

func hashForJWSAlg(alg string, signingInput []byte) (crypto.Hash, []byte, error) {
	switch alg {
	case "RS256", "PS256", "ES256":
		sum := sha256.Sum256(signingInput)
		return crypto.SHA256, sum[:], nil
	case "RS384", "PS384", "ES384":
		sum := sha512.Sum384(signingInput)
		return crypto.SHA384, sum[:], nil
	case "RS512", "PS512", "ES512":
		sum := sha512.Sum512(signingInput)
		return crypto.SHA512, sum[:], nil
	case "EdDSA":
		return 0, signingInput, nil
	default:
		return 0, nil, fmt.Errorf("unsupported JWS algorithm %q", alg)
	}
}

func verifyJWSWithKeys(keys []oidcJWK, kty, alg, kid string, hashAlg crypto.Hash, digest, sigBytes []byte) (bool, error) {
	candidates := matchJWKs(keys, kty, alg, kid)
	if len(candidates) == 0 {
		return false, nil
	}
	var lastErr error
	for _, jwk := range candidates {
		switch kty {
		case "RSA":
			pub, err := parseRSAPublicKey(jwk)
			if err != nil {
				lastErr = err
				continue
			}
			if strings.HasPrefix(alg, "PS") {
				if err := rsa.VerifyPSS(pub, hashAlg, digest, sigBytes, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto, Hash: hashAlg}); err != nil {
					lastErr = fmt.Errorf("invalid %s signature: %w", alg, err)
					continue
				}
			} else {
				if err := rsa.VerifyPKCS1v15(pub, hashAlg, digest, sigBytes); err != nil {
					lastErr = fmt.Errorf("invalid %s signature: %w", alg, err)
					continue
				}
			}
			return true, nil
		case "EC":
			pub, coordLen, err := parseECPublicKeyForAlg(jwk, alg)
			if err != nil {
				lastErr = err
				continue
			}
			if verifyECDSASignature(pub, digest, sigBytes, coordLen) {
				return true, nil
			}
			lastErr = fmt.Errorf("invalid %s signature", alg)
		case "OKP":
			pub, err := parseEd25519PublicKey(jwk)
			if err != nil {
				lastErr = err
				continue
			}
			if len(sigBytes) == ed25519.SignatureSize && ed25519.Verify(pub, digest, sigBytes) {
				return true, nil
			}
			lastErr = errors.New("invalid EdDSA signature")
		}
	}
	return true, lastErr
}

func validateOIDCIDTokenClaims(claims *oidcIDTokenClaims, docIssuer, cfgIssuer, clientID, expectedNonce string, nowUnix int64) error {
	if strings.TrimSpace(claims.Sub) == "" {
		return errors.New("token missing subject claim")
	}
	iss := strings.TrimRight(strings.TrimSpace(claims.Iss), "/")
	expectedDocIss := strings.TrimRight(strings.TrimSpace(docIssuer), "/")
	expectedCfgIss := strings.TrimRight(strings.TrimSpace(cfgIssuer), "/")
	if iss == "" || iss != expectedCfgIss || iss != expectedDocIss {
		return fmt.Errorf("unexpected issuer %q", claims.Iss)
	}

	audOK := slices.Contains(claims.Aud, clientID)
	if !audOK {
		return fmt.Errorf("token audience %v does not contain client_id %q", claims.Aud, clientID)
	}
	if len(claims.Aud) > 1 {
		if strings.TrimSpace(claims.Azp) != clientID {
			return fmt.Errorf("multi-audience token azp %q does not match client_id %q", claims.Azp, clientID)
		}
	} else if strings.TrimSpace(claims.Azp) != "" && strings.TrimSpace(claims.Azp) != clientID {
		return fmt.Errorf("token azp %q does not match client_id %q", claims.Azp, clientID)
	}

	if claims.Exp <= 0 || nowUnix >= claims.Exp+jwtClockSkewSeconds {
		return errors.New("token expired")
	}
	if claims.Nbf > 0 && nowUnix+jwtClockSkewSeconds < claims.Nbf {
		return errors.New("token not yet valid")
	}
	if claims.Iat > 0 && claims.Iat > nowUnix+jwtClockSkewSeconds {
		return errors.New("token issued in the future")
	}
	if expectedNonce != "" {
		if claims.Nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
			return errors.New("token nonce missing or mismatch")
		}
	}
	return nil
}

func mapOIDCGroupsToRole(groups, adminGroups, operatorGroups []string, defaultRole string) string {
	if hasGroupMatch(groups, adminGroups) {
		return "admin"
	}
	if hasGroupMatch(groups, operatorGroups) {
		return "operator"
	}
	return defaultRole
}

func matchJWKs(keys []oidcJWK, kty, alg, kid string) []oidcJWK {
	var out []oidcJWK
	for _, k := range keys {
		if k.Kty != kty {
			continue
		}
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if k.Alg != "" && alg != "" && k.Alg != alg {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		out = append(out, k)
	}
	return out
}

func parseRSAPublicKey(jwk oidcJWK) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(jwk.N)
	if err != nil || len(nBytes) == 0 {
		return nil, errors.New("invalid RSA JWK modulus")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(jwk.E)
	if err != nil || len(eBytes) == 0 {
		return nil, errors.New("invalid RSA JWK exponent")
	}
	eBig := new(big.Int).SetBytes(eBytes)
	if !eBig.IsInt64() {
		return nil, errors.New("RSA JWK exponent out of range")
	}
	eVal := eBig.Int64()
	if eVal < 3 || eVal > math.MaxInt32 || eVal%2 == 0 {
		return nil, errors.New("invalid RSA JWK exponent value")
	}
	nBig := new(big.Int).SetBytes(nBytes)
	if nBig.BitLen() < 2048 {
		return nil, errors.New("RSA JWK modulus too small (minimum 2048 bits)")
	}
	return &rsa.PublicKey{N: nBig, E: int(eVal)}, nil
}

func parseECPublicKeyForAlg(jwk oidcJWK, alg string) (*ecdsa.PublicKey, int, error) {
	var (
		wantCrv  string
		curve    elliptic.Curve
		coordLen int
	)
	switch alg {
	case "ES256":
		wantCrv, curve, coordLen = "P-256", elliptic.P256(), 32
	case "ES384":
		wantCrv, curve, coordLen = "P-384", elliptic.P384(), 48
	case "ES512":
		wantCrv, curve, coordLen = "P-521", elliptic.P521(), 66
	default:
		return nil, 0, fmt.Errorf("unsupported EC JWS algorithm %q", alg)
	}
	if jwk.Crv != wantCrv {
		return nil, 0, fmt.Errorf("EC JWK curve %q does not match %s (want %s)", jwk.Crv, alg, wantCrv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return nil, 0, fmt.Errorf("decode EC JWK x: %w", err)
	}
	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	if err != nil {
		return nil, 0, fmt.Errorf("decode EC JWK y: %w", err)
	}
	if len(xBytes) == 0 || len(xBytes) > coordLen || len(yBytes) == 0 || len(yBytes) > coordLen {
		return nil, 0, fmt.Errorf("invalid %s coordinate length", wantCrv)
	}
	uncompressed := make([]byte, 1+2*coordLen)
	uncompressed[0] = 0x04
	copy(uncompressed[1+coordLen-len(xBytes):1+coordLen], xBytes)
	copy(uncompressed[1+2*coordLen-len(yBytes):], yBytes)
	pub, err := ecdsa.ParseUncompressedPublicKey(curve, uncompressed)
	if err != nil {
		return nil, 0, fmt.Errorf("invalid %s public key point: %w", wantCrv, err)
	}
	return pub, coordLen, nil
}

func verifyECDSASignature(pub *ecdsa.PublicKey, digest, sigBytes []byte, coordLen int) bool {
	// RFC 7518 Section 3.4: JWS ECDSA signature is raw R || S, each padded to coordLen bytes.
	if len(sigBytes) != 2*coordLen {
		return false
	}
	r := new(big.Int).SetBytes(sigBytes[:coordLen])
	s := new(big.Int).SetBytes(sigBytes[coordLen:])
	return ecdsa.Verify(pub, digest, r, s)
}

func parseEd25519PublicKey(jwk oidcJWK) (ed25519.PublicKey, error) {
	if jwk.Crv != "Ed25519" {
		return nil, fmt.Errorf("unsupported OKP curve %q", jwk.Crv)
	}
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	if err != nil {
		return nil, fmt.Errorf("decode OKP JWK x: %w", err)
	}
	if len(xBytes) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key length")
	}
	return ed25519.PublicKey(xBytes), nil
}

func extractOIDCUsername(claims *oidcIDTokenClaims) string {
	for _, candidate := range []string{claims.PreferredUsername, claims.Email, claims.Sub} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func extractOIDCDisplayName(claims *oidcIDTokenClaims, fallback string) string {
	fullName := strings.TrimSpace(claims.GivenName + " " + claims.FamilyName)
	for _, candidate := range []string{claims.Name, fullName, claims.Email, fallback} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}

func hasGroupMatch(userGroups, targetGroups []string) bool {
	if len(userGroups) == 0 || len(targetGroups) == 0 {
		return false
	}
	for _, ug := range userGroups {
		ugTrim := strings.TrimSpace(ug)
		if ugTrim == "" {
			continue
		}
		for _, tg := range targetGroups {
			if strings.EqualFold(ugTrim, strings.TrimSpace(tg)) {
				return true
			}
		}
	}
	return false
}

// acceptHeaderWantsJSON parses RFC 9110 Accept media-type quality weights so browser
// headers (e.g. "text/html,application/xhtml+xml,application/xml;q=0.9,application/json;q=0.8")
// prefer HTML 302 redirects instead of dumping raw JSON + JWT into the browser.
func acceptHeaderWantsJSON(values []string) bool {
	if len(values) == 0 {
		return false
	}
	jsonQ := -1.0
	htmlQ := -1.0
	for _, hdr := range values {
		for part := range strings.SplitSeq(hdr, ",") {
			segs := strings.Split(part, ";")
			mediaType := strings.ToLower(strings.TrimSpace(segs[0]))
			if mediaType == "" {
				continue
			}
			q := 1.0
			valid := true
			for _, param := range segs[1:] {
				k, v, ok := strings.Cut(param, "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
					valid = false
					break
				}
				q = parsed
			}
			if !valid {
				continue
			}
			switch {
			case mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json")):
				if q > jsonQ {
					jsonQ = q
				}
			case mediaType == "text/html" || mediaType == "application/xhtml+xml":
				if q > htmlQ {
					htmlQ = q
				}
			}
		}
	}
	if jsonQ <= 0 {
		return false
	}
	if htmlQ > 0 && htmlQ >= jsonQ {
		return false
	}
	return true
}

func sanitizeOIDCErrorCode(raw string) string {
	const maxLen = 64
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxLen))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxLen {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
