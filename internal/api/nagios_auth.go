// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/nagcgi"
)

const (
	// How long the password of a request without session is not verified again: hashing one is
	// meant to be slow, and tools send it with every request.
	basicAuthTTL        = time.Minute
	basicAuthMaxEntries = 1024
)

// basicAuthCache remembers who the last credentials verified belong to. It never holds a password.
type basicAuthCache struct {
	mu      sync.Mutex
	key     []byte
	entries map[[sha256.Size]byte]basicAuthEntry
}

type basicAuthEntry struct {
	claims       *Claims
	htpasswdHash string
	until        time.Time
}

// fingerprint of credentials, which means nothing to another process.
func (c *basicAuthCache) fingerprint(username, password string) (sum [sha256.Size]byte) {
	c.mu.Lock()
	if c.key == nil {
		c.key = make([]byte, sha256.Size)
		_, _ = rand.Read(c.key) //nolint:errcheck // never fails
	}
	mac := hmac.New(sha256.New, c.key)
	c.mu.Unlock()
	mac.Write([]byte(strconv.Itoa(len(username)) + ":" + username + password))
	mac.Sum(sum[:0])
	return sum
}

func (c *basicAuthCache) get(sum [sha256.Size]byte) (basicAuthEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, known := c.entries[sum]; known && time.Now().Before(e.until) {
		return e, true
	}
	return basicAuthEntry{}, false
}

func (c *basicAuthCache) delete(sum [sha256.Size]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, sum)
}

func (c *basicAuthCache) put(sum [sha256.Size]byte, claims *Claims, htpasswdHash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= basicAuthMaxEntries || c.entries == nil {
		c.entries = make(map[[sha256.Size]byte]basicAuthEntry)
	}
	c.entries[sum] = basicAuthEntry{claims: claims, htpasswdHash: htpasswdHash, until: time.Now().Add(basicAuthTTL)}
}

// basicClaims verifies the credentials of a request: known is false when they are wrong, and
// retryAfter tells to come back later after too many failures.
func (s *Server) basicClaims(r *http.Request, username, password string) (claims *Claims, known bool, retryAfter time.Duration, err error) {
	username = strings.TrimSpace(username)
	sum := s.basicAuth.fingerprint(username, password)
	if entry, ok := s.basicAuth.get(sum); ok && entry.claims != nil {
		valid := true
		if entry.claims.AuthSource == htpasswdAuthSource {
			// Re-check current htpasswd file entry so deleted or password-changed htpasswd users
			// are invalidated immediately instead of being accepted for basicAuthTTL (60s).
			if s.htpasswd == nil {
				valid = false
			} else if curHash, exists := s.htpasswd.lookup(username); !exists || curHash != entry.htpasswdHash {
				valid = false
			}
		}
		if valid {
			return entry.claims, true, 0, nil
		}
		s.basicAuth.delete(sum)
	}
	clientIP := ClientIPWithTrustedProxies(r, s.trustedProxies)
	if blocked, after := s.loginBackoff.Check(username, clientIP); blocked {
		return nil, false, max(after, time.Second), nil
	}
	if allowed, after := s.loginLimiter.Allow(clientIP); !allowed {
		return nil, false, max(after, time.Second), nil
	}
	u, ok, err := s.verifyCredentials(r.Context(), username, password)
	if err != nil {
		return nil, false, 0, err
	}
	if !ok {
		s.loginBackoff.RecordFailure(username, clientIP)
		return nil, false, 0, nil
	}
	s.loginBackoff.RecordSuccess(username, clientIP)
	token, _, err := s.issueSessionToken(r.Context(), u)
	if err != nil {
		return nil, false, 0, err
	}
	if claims, err = s.auth.VerifyToken(token); err != nil {
		return nil, false, 0, err
	}
	var htHash string
	if claims.AuthSource == htpasswdAuthSource && s.htpasswd != nil {
		htHash, _ = s.htpasswd.lookup(username)
	}
	s.basicAuth.put(sum, claims, htHash)
	return claims, true, 0, nil
}

// cgiAuth wraps the CGIs of Nagios. They take the sessions of the web interface, and the user name
// and password that a browser or a tool sends to a web server, as they do for Nagios.
func (s *Server) cgiAuth(next http.HandlerFunc) http.HandlerFunc {
	scoped := s.withCGIRights(next)
	return func(w http.ResponseWriter, r *http.Request) {
		challenge := func(code, detail string) {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nagios Access", charset="UTF-8"`)
			writeProblemReq(w, r, http.StatusUnauthorized, code, detail)
		}
		username, password, isBasic := r.BasicAuth()
		var claims *Claims
		if isBasic {
			known, retryAfter, err := false, time.Duration(0), error(nil)
			claims, known, retryAfter, err = s.basicClaims(r, username, password)
			switch {
			case err != nil:
				s.writeInternalError(w, r, "login lookup failed", err)
				return
			case retryAfter > 0:
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
				writeProblemReq(w, r, http.StatusTooManyRequests, "account_backoff", "too many failed login attempts; please retry later")
				return
			case !known:
				challenge("invalid_credentials", "invalid credentials")
				return
			}
		} else {
			token, _ := extractAuthToken(r)
			if token == "" {
				challenge("missing_token", "missing authentication token")
				return
			}
			var err error
			if claims, err = s.auth.VerifyToken(token); err != nil {
				challenge("invalid_token", err.Error())
				return
			}
		}
		if err := s.verifyTokenVersion(r.Context(), claims); err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nagios Access", charset="UTF-8"`)
			s.writeVerifyTokenVersionError(w, r, err)
			return
		}
		// A browser adds the cookie, or the password it remembers, to the requests that another site
		// has it send.
		_, src := extractAuthToken(r)
		if isBasic && fromBrowser(r) || !isBasic && src == authSourceCookie {
			if err := s.verifyCookieCSRF(r); err != nil {
				writeProblemReq(w, r, http.StatusForbidden, "csrf_rejected", err.Error())
				return
			}
		}
		scoped(w, r.WithContext(context.WithValue(r.Context(), claimsKey, claims)))
	}
}

// fromBrowser reports whether a request has the headers that a browser adds and that tools do not.
func fromBrowser(r *http.Request) bool {
	return r.Header.Get("Origin") != "" || r.Header.Get("Referer") != "" || r.Header.Get("Sec-Fetch-Site") != ""
}

const cgiAccessKey ctxKey = "cgi_access"

// cgiAccess is what a user may do with the CGIs of Nagios.
type cgiAccess struct {
	config *nagcgi.Config
	rights nagcgi.Rights
	// commands is what they may send commands about, and program whether cgi.cfg lets them stop
	// and restart it.
	commands *catalog.Scope
	program  bool
}

func cgiAccessOf(r *http.Request) *cgiAccess {
	if access, ok := r.Context().Value(cgiAccessKey).(*cgiAccess); ok {
		return access
	}
	return &cgiAccess{config: nagcgi.DefaultConfig(), rights: nagcgi.Rights{ReadOnly: true}, commands: &catalog.Scope{}}
}

// withCGIRights is withScope for the CGIs of Nagios, where cgi.cfg gives rights to users on top of
// those of their role.
func (s *Server) withCGIRights(next http.HandlerFunc) http.HandlerFunc {
	return s.withScope(func(w http.ResponseWriter, r *http.Request) {
		claims, scope := currentClaims(r), scopeOf(r)
		cfg, err := s.cgiConfig.load()
		if err != nil {
			s.writeInternalError(w, r, "read cgi.cfg failed", err)
			return
		}
		all, viewer := scope.Unrestricted(), isViewerRole(claims.Role)
		access := &cgiAccess{config: cfg, commands: scope, rights: nagcgi.Rights{
			AllHosts: all, AllServices: all, HostCommands: all && !viewer, ServiceCommands: all && !viewer,
			SystemCommands: isAdminRole(claims.Role), SystemInformation: all, ConfigurationSee: all, ReadOnly: viewer,
		}}
		var cat *catalog.Catalog
		if s.cgiConfig.path != "" && s.config != nil {
			cat, err = s.configCatalog(r.Context())
			if err != nil {
				s.writeBadGatewayError(w, r, "read the configuration failed", err)
				return
			}
			contact, err := s.contactOf(r.Context(), claims)
			if err != nil {
				s.writeBadGatewayError(w, r, "read the contact failed", err)
				return
			}
			access.add(cfg.Granted(claims.Username, contact, cat), cat)
		}
		ctx := context.WithValue(r.Context(), cgiAccessKey, access)
		switch {
		case access.rights.AllHosts && access.rights.AllServices:
			ctx = context.WithValue(ctx, scopeKey, catalog.Everything())
		case access.rights.AllHosts || access.rights.AllServices:
			ctx = context.WithValue(ctx, scopeKey, cat.WidenScope(scope, access.rights.AllHosts, access.rights.AllServices))
		}
		next(w, r.WithContext(ctx))
	})
}

// add gives the rights of cgi.cfg. It only takes one away: that of sending commands.
func (a *cgiAccess) add(granted nagcgi.Rights, cat *catalog.Catalog) {
	r := &a.rights
	r.AllHosts = r.AllHosts || granted.AllHosts
	r.AllServices = r.AllServices || granted.AllServices
	r.HostCommands = r.HostCommands || granted.HostCommands
	r.ServiceCommands = r.ServiceCommands || granted.ServiceCommands
	r.SystemCommands = r.SystemCommands || granted.SystemCommands
	r.SystemInformation = r.SystemInformation || granted.SystemInformation
	r.ConfigurationSee = r.ConfigurationSee || granted.ConfigurationSee
	if granted.HostCommands || granted.ServiceCommands || granted.SystemCommands {
		r.ReadOnly = false
	}
	r.ReadOnly = r.ReadOnly || granted.ReadOnly
	switch {
	case r.HostCommands && r.ServiceCommands:
		a.commands = catalog.Everything()
	case r.HostCommands || r.ServiceCommands:
		a.commands = cat.WidenScope(a.commands, r.HostCommands, r.ServiceCommands)
	}
	a.program = granted.SystemCommands
}

// cgiConfigFile is cgi.cfg, read again when it changes.
type cgiConfigFile struct {
	path   string
	logger *slog.Logger

	mu       sync.Mutex
	config   *nagcgi.Config
	modified time.Time
	size     int64
}

func (f *cgiConfigFile) load() (*nagcgi.Config, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" {
		if f.config == nil {
			f.config = nagcgi.DefaultConfig()
		}
		return f.config, nil
	}
	info, err := os.Stat(f.path)
	if err != nil {
		return nil, err
	}
	if f.config != nil && info.ModTime().Equal(f.modified) && info.Size() == f.size {
		return f.config, nil
	}
	config, err := nagcgi.LoadConfig(f.path)
	if err != nil {
		return nil, err
	}
	if len(config.Ignored) > 0 {
		f.logger.Info("cgi.cfg has directives without effect here", "path", f.path, "directives", config.Ignored)
	}
	f.config, f.modified, f.size = config, info.ModTime(), info.Size()
	return config, nil
}
