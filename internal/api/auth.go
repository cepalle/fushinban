// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/shinken-go/internal/store"
)

type ctxKey string

const claimsKey ctxKey = "auth_claims"

// Claims represents a signed HMAC-SHA256 JWT payload.
type Claims struct {
	Sub         int64  `json:"sub"`
	Username    string `json:"username"`
	Role        string `json:"role"`
	DisplayName string `json:"display_name"`
	Iat         int64  `json:"iat"`
	Exp         int64  `json:"exp"`
}

// AuthManager handles bcrypt passwords, JWT issuance/verification, and RBAC.
type AuthManager struct {
	secret []byte
	ttl    time.Duration
}

func NewAuthManager(secret string, ttl time.Duration) *AuthManager {
	if secret == "" {
		secret = "shinken-go-dev-secret-change-in-production"
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &AuthManager{secret: []byte(secret), ttl: ttl}
}

func (a *AuthManager) SeedDefaultAdmin(ctx context.Context, st store.Store, username, password string) error {
	count, err := st.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	if username == "" {
		username = "admin"
	}
	if password == "" {
		password = "shinken-admin"
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = st.CreateUser(ctx, store.User{
		Username:     username,
		PasswordHash: string(hash),
		Role:         "admin",
		DisplayName:  "Administrator",
	})
	if err != nil {
		// Active-active multi-Broker startup race: a peer Broker may have seeded the
		// default admin concurrently right after CountUsers() returned 0.
		if existing, getErr := st.GetUserByUsername(ctx, username); getErr == nil && existing != nil {
			return nil
		}
		if n, countErr := st.CountUsers(ctx); countErr == nil && n > 0 {
			return nil
		}
	}
	return err
}

func (a *AuthManager) IssueToken(u *store.User) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(a.ttl)
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(Claims{
		Sub:         u.ID,
		Username:    u.Username,
		Role:        u.Role,
		DisplayName: u.DisplayName,
		Iat:         now.Unix(),
		Exp:         exp.Unix(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signing := header + "." + payload
	sig := a.sign(signing)
	return signing + "." + sig, exp, nil
}

func (a *AuthManager) VerifyToken(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed token")
	}
	signing := parts[0] + "." + parts[1]
	expected := a.sign(signing)
	if !hmac.Equal([]byte(parts[2]), []byte(expected)) {
		return nil, fmt.Errorf("invalid token signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid token payload")
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("decode token claims: %w", err)
	}
	if time.Now().UTC().Unix() >= c.Exp {
		return nil, fmt.Errorf("token expired")
	}
	return &c, nil
}

func (a *AuthManager) sign(input string) string {
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(input))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func extractBearerOrQuery(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		return q
	}
	return ""
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := extractBearerOrQuery(r)
		if tok == "" {
			writeProblem(w, http.StatusUnauthorized, "missing authentication token")
			return
		}
		claims, err := s.auth.VerifyToken(tok)
		if err != nil {
			writeProblem(w, http.StatusUnauthorized, err.Error())
			return
		}
		ctx := context.WithValue(r.Context(), claimsKey, claims)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireRole(roles []string, next http.HandlerFunc) http.HandlerFunc {
	allowed := make(map[string]bool, len(roles))
	for _, r := range roles {
		allowed[r] = true
	}
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		claims := currentClaims(r)
		if claims == nil || !allowed[claims.Role] {
			writeProblem(w, http.StatusForbidden, "insufficient role permissions")
			return
		}
		next(w, r)
	})
}

func currentClaims(r *http.Request) *Claims {
	c, _ := r.Context().Value(claimsKey).(*Claims)
	return c
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	u, err := s.store.GetUserByUsername(r.Context(), strings.TrimSpace(req.Username))
	if err != nil {
		writeProblem(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)); err != nil {
		writeProblem(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	tok, exp, err := s.auth.IssueToken(u)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "failed to issue token")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      tok,
		"expires_at": exp,
		"user": map[string]any{
			"id":           u.ID,
			"username":     u.Username,
			"role":         u.Role,
			"display_name": u.DisplayName,
		},
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := currentClaims(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           claims.Sub,
		"username":     claims.Username,
		"role":         claims.Role,
		"display_name": claims.DisplayName,
	})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(users))
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		Role        string `json:"role"`
		DisplayName string `json:"display_name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Role = strings.ToLower(strings.TrimSpace(req.Role))
	if req.Username == "" || len(req.Password) < 6 {
		writeProblem(w, http.StatusBadRequest, "username required and password must be >= 6 chars")
		return
	}
	if !isValidRole(req.Role) {
		writeProblem(w, http.StatusBadRequest, "role must be admin, operator, or viewer")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "hash failed")
		return
	}
	u, err := s.store.CreateUser(r.Context(), store.User{
		Username:     req.Username,
		PasswordHash: string(hash),
		Role:         req.Role,
		DisplayName:  req.DisplayName,
	})
	if err != nil {
		writeProblem(w, http.StatusConflict, err.Error())
		return
	}
	u.PasswordHash = ""
	_ = s.store.AppendAudit(r.Context(), currentClaims(r).Username, "CREATE_USER", u.Username, mustJSON(map[string]string{"role": u.Role}))
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req struct {
		Role        *string `json:"role"`
		DisplayName *string `json:"display_name"`
		Password    *string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}

	target, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "user not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}

	newRole := target.Role
	if req.Role != nil && strings.TrimSpace(*req.Role) != "" {
		normalized := strings.ToLower(strings.TrimSpace(*req.Role))
		if !isValidRole(normalized) {
			writeProblem(w, http.StatusBadRequest, "role must be admin, operator, or viewer")
			return
		}
		newRole = normalized
	}

	newDisplayName := target.DisplayName
	if req.DisplayName != nil {
		newDisplayName = *req.DisplayName
	}

	var passwordHash string
	if req.Password != nil && *req.Password != "" {
		if len(*req.Password) < 6 {
			writeProblem(w, http.StatusBadRequest, "password must be >= 6 chars")
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(*req.Password), bcrypt.DefaultCost)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, "hash failed")
			return
		}
		passwordHash = string(hash)
	}

	if target.Role == "admin" && newRole != "admin" {
		admins, err := s.countAdmins(r.Context())
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		if admins <= 1 {
			writeProblem(w, http.StatusBadRequest, "cannot demote the last admin user")
			return
		}
	}

	updated, err := s.store.UpdateUser(r.Context(), id, newRole, newDisplayName, passwordHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "user not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	updated.PasswordHash = ""
	_ = s.store.AppendAudit(r.Context(), currentClaims(r).Username, "UPDATE_USER", updated.Username, mustJSON(map[string]any{
		"id":               updated.ID,
		"role":             updated.Role,
		"display_name":     updated.DisplayName,
		"password_changed": passwordHash != "",
	}))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeProblem(w, http.StatusBadRequest, "invalid user id")
		return
	}
	claims := currentClaims(r)
	if claims != nil && claims.Sub == id {
		writeProblem(w, http.StatusBadRequest, "cannot delete your own account")
		return
	}

	target, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "user not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	if target.Role == "admin" {
		admins, err := s.countAdmins(r.Context())
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		if admins <= 1 {
			writeProblem(w, http.StatusBadRequest, "cannot delete the last admin user")
			return
		}
	}

	if err := s.store.DeleteUser(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "user not found")
			return
		}
		writeProblem(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.store.AppendAudit(r.Context(), claims.Username, "DELETE_USER", target.Username, mustJSON(map[string]any{
		"id":   target.ID,
		"role": target.Role,
	}))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func isValidRole(role string) bool {
	return role == "admin" || role == "operator" || role == "viewer"
}

func (s *Server) countAdmins(ctx context.Context) (int, error) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, u := range users {
		if u.Role == "admin" {
			count++
		}
	}
	return count, nil
}
