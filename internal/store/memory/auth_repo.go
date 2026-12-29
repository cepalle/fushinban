// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/store"
)

func (s *Store) CountUsers(_ context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.users), nil
}

func (s *Store) CreateUser(_ context.Context, u store.User) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[u.Username]; exists {
		return nil, store.ErrConflict
	}
	if u.OIDCIssuer != "" && u.OIDCSubject != "" {
		for _, existing := range s.users {
			if existing.OIDCIssuer == u.OIDCIssuer && existing.OIDCSubject == u.OIDCSubject {
				return nil, store.ErrConflict
			}
		}
	}
	now := time.Now().UTC()
	s.nextID++
	u.ID = s.nextID
	if u.AuthSource == "" {
		u.AuthSource = "local"
	}
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByUsername(_ context.Context, username string) (*store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByID(_ context.Context, id int64) (*store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.ID == id {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) UpdateUser(_ context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			bump := false
			if role != "" && role != u.Role {
				u.Role = role
				bump = true
			}
			u.DisplayName = displayName
			if passwordHash != "" {
				u.PasswordHash = passwordHash
				bump = true
			}
			if bump {
				u.TokenVersion++
			}
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) DeleteUser(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			delete(s.users, uname)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) ListUsers(_ context.Context) ([]store.User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]store.User, 0, len(s.users))
	for _, u := range s.users {
		u.PasswordHash = ""
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (s *Store) GetUserTokenVersion(_ context.Context, userID int64) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.ID == userID {
			return u.TokenVersion, nil
		}
	}
	return 0, store.ErrNotFound
}

func (s *Store) BumpUserTokenVersion(_ context.Context, userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for uname, u := range s.users {
		if u.ID == userID {
			u.TokenVersion++
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) GetUserByOIDC(_ context.Context, issuer, subject string) (*store.User, error) {
	if issuer == "" || subject == "" {
		return nil, store.ErrNotFound
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.OIDCIssuer == issuer && u.OIDCSubject == subject {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) CreateOIDCUser(_ context.Context, u store.User, issuer, subject string) (*store.User, error) {
	if strings.TrimSpace(u.Username) == "" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return nil, store.ErrValidation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.users[u.Username]; exists {
		return nil, store.ErrConflict
	}
	for _, existing := range s.users {
		if existing.OIDCIssuer == issuer && existing.OIDCSubject == subject {
			return nil, store.ErrConflict
		}
	}
	now := time.Now().UTC()
	s.nextID++
	u.ID = s.nextID
	u.AuthSource = "oidc"
	u.OIDCIssuer = issuer
	u.OIDCSubject = subject
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	cp := u
	return &cp, nil
}

const (
	maxOIDCStates = 10000
	maxSSETickets = 10000
)

func evictBoundedMap[V any](m map[string]V, maxSize int, now time.Time, expiresAt func(V) time.Time) {
	if len(m) < maxSize {
		return
	}
	for k, v := range m {
		if !expiresAt(v).After(now) {
			delete(m, k)
		}
	}
	if len(m) < maxSize {
		return
	}
	evictCount := max(maxSize/10, 1)
	type keyExp struct {
		key string
		exp time.Time
	}
	items := make([]keyExp, 0, len(m))
	for k, v := range m {
		items = append(items, keyExp{key: k, exp: expiresAt(v)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].exp.Before(items[j].exp) })
	for i := range min(evictCount, len(items)) {
		delete(m, items[i].key)
	}
}

func (s *Store) SaveOIDCState(_ context.Context, state string, data store.OIDCState) error {
	if strings.TrimSpace(state) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.oidcStates[state]; !exists {
		evictBoundedMap(s.oidcStates, maxOIDCStates, now, func(v store.OIDCState) time.Time { return v.ExpiresAt })
	}
	data.ExpiresAt = data.ExpiresAt.UTC()
	s.oidcStates[state] = data
	return nil
}

func (s *Store) ConsumeOIDCState(_ context.Context, state string) (store.OIDCState, bool, error) {
	if strings.TrimSpace(state) == "" {
		return store.OIDCState{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.oidcStates[state]
	if !ok {
		return store.OIDCState{}, false, nil
	}
	delete(s.oidcStates, state)
	if !data.ExpiresAt.After(time.Now().UTC()) {
		return store.OIDCState{}, false, nil
	}
	return data, true, nil
}

func (s *Store) SaveSSETicket(_ context.Context, ticketHash string, t store.SSETicket) error {
	if strings.TrimSpace(ticketHash) == "" || strings.TrimSpace(t.Username) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sseTickets[ticketHash]; !exists {
		evictBoundedMap(s.sseTickets, maxSSETickets, now, func(v store.SSETicket) time.Time { return v.ExpiresAt })
	}
	t.ExpiresAt = t.ExpiresAt.UTC()
	if !t.SessionExp.IsZero() {
		t.SessionExp = t.SessionExp.UTC()
	}
	s.sseTickets[ticketHash] = t
	return nil
}

func (s *Store) ConsumeSSETicket(_ context.Context, ticketHash string) (store.SSETicket, bool, error) {
	if strings.TrimSpace(ticketHash) == "" {
		return store.SSETicket{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.sseTickets[ticketHash]
	if !ok {
		return store.SSETicket{}, false, nil
	}
	delete(s.sseTickets, ticketHash)
	if !t.ExpiresAt.After(time.Now().UTC()) {
		return store.SSETicket{}, false, nil
	}
	return t, true, nil
}
