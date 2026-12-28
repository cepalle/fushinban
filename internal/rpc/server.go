// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
)

const TokenHeader = "X-Shinken-Token"

// FormatBaseURL builds a normalized http://host:port URL safe for IPv6 literals.
func FormatBaseURL(address string, port int) string {
	return FormatBaseURLWithScheme("http", address, port)
}

// FormatBaseURLWithScheme builds a normalized scheme://host:port URL safe for IPv6 literals.
func FormatBaseURLWithScheme(scheme, address string, port int) string {
	addr := strings.TrimSpace(address)
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	if scheme == "" {
		scheme = "http"
	}
	if addr == "" || addr == "0.0.0.0" || addr == "::" {
		addr = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(addr, strconv.Itoa(port))
}

// AuthMiddleware enforces X-Shinken-Token when token is non-empty.
func AuthMiddleware(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get(TokenHeader))
		if len(got) != len(want) || subtle.ConstantTimeCompare(got, want) != 1 {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid rpc token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WriteJSON serializes v as JSON with status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// DecodeJSON decodes a bounded JSON request body.
func DecodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid json payload: %w", err)
	}
	return nil
}
