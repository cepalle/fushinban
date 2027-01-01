// SPDX-License-Identifier: AGPL-3.0-or-later

package memory

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/store"
)

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	if err := checkCtx(ctx); err != nil {
		return 0, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	return len(s.users), nil
}

func (s *Store) CreateUser(ctx context.Context, u store.User) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if !store.ValidateUserRole(u.Role) {
		return nil, store.ErrValidation
	}
	if u.AuthSource == "" {
		u.AuthSource = "local"
	}
	if u.AuthSource != "local" && u.AuthSource != "oidc" {
		return nil, store.ErrValidation
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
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
	u.ContactName = strings.TrimSpace(u.ContactName)
	now := time.Now().UTC()
	u.ID = s.nextID.Add(1)
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	s.changed(KindUser, u.Username)
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	u, ok := s.users[username]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := u
	return &cp, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	for _, u := range s.users {
		if u.ID == id {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) countAdminsLocked() int {
	n := 0
	for _, u := range s.users {
		if u.Role == "admin" {
			n++
		}
	}
	return n
}

func (s *Store) UpdateUser(ctx context.Context, id int64, role, displayName, passwordHash string) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if role != "" && !store.ValidateUserRole(role) {
		return nil, store.ErrValidation
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			if u.Role == "admin" && role != "" && role != "admin" && s.countAdminsLocked() <= 1 {
				return nil, store.ErrLastAdmin
			}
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
			s.changed(KindUser, uname)
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) SetUserContactName(ctx context.Context, id int64, contactName string) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			u.ContactName = strings.TrimSpace(contactName)
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			s.changed(KindUser, uname)
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) SetUserCanManageConfig(ctx context.Context, id int64, allowed bool) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			u.CanManageConfig = allowed
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			s.changed(KindUser, uname)
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == id {
			if u.Role == "admin" && s.countAdminsLocked() <= 1 {
				return store.ErrLastAdmin
			}
			delete(s.users, uname)
			s.changed(KindUser, uname)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	out := make([]store.User, 0, len(s.users))
	for _, u := range s.users {
		u.PasswordHash = ""
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (s *Store) GetUserTokenVersion(ctx context.Context, userID int64) (int64, error) {
	if err := checkCtx(ctx); err != nil {
		return 0, err
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	for _, u := range s.users {
		if u.ID == userID {
			return u.TokenVersion, nil
		}
	}
	return 0, store.ErrNotFound
}

func (s *Store) BumpUserTokenVersion(ctx context.Context, userID int64) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == userID {
			u.TokenVersion++
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			s.changed(KindUser, uname)
			return nil
		}
	}
	return store.ErrNotFound
}

// SetUserTokenVersion implements store.UserTokenVersionSetter.
func (s *Store) SetUserTokenVersion(ctx context.Context, userID, version int64) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if version < 1 {
		return store.ErrValidation
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	for uname, u := range s.users {
		if u.ID == userID {
			u.TokenVersion = version
			u.UpdatedAt = time.Now().UTC()
			s.users[uname] = u
			s.changed(KindUser, uname)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) GetUserByOIDC(ctx context.Context, issuer, subject string) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if issuer == "" || subject == "" {
		return nil, store.ErrNotFound
	}
	s.opsMu.RLock()
	defer s.opsMu.RUnlock()
	for _, u := range s.users {
		if u.OIDCIssuer == issuer && u.OIDCSubject == subject {
			cp := u
			return &cp, nil
		}
	}
	return nil, store.ErrNotFound
}

func (s *Store) CreateOIDCUser(ctx context.Context, u store.User, issuer, subject string) (*store.User, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(u.Username) == "" || strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" || !store.ValidateUserRole(u.Role) {
		return nil, store.ErrValidation
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, exists := s.users[u.Username]; exists {
		return nil, store.ErrConflict
	}
	for _, existing := range s.users {
		if existing.OIDCIssuer == issuer && existing.OIDCSubject == subject {
			return nil, store.ErrConflict
		}
	}
	u.ContactName = strings.TrimSpace(u.ContactName)
	now := time.Now().UTC()
	u.ID = s.nextID.Add(1)
	u.AuthSource = "oidc"
	u.OIDCIssuer = issuer
	u.OIDCSubject = subject
	u.TokenVersion = 1
	u.CreatedAt = now
	u.UpdatedAt = now
	s.users[u.Username] = u
	s.changed(KindUser, u.Username)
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

func (s *Store) SaveOIDCState(ctx context.Context, state string, data store.OIDCState) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(state) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, exists := s.oidcStates[state]; !exists {
		observeMapPeak(len(s.oidcStates), &s.peakOIDCStates)
		evictBoundedMap(s.oidcStates, maxOIDCStates, now, func(v store.OIDCState) time.Time { return v.ExpiresAt })
	}
	data.ExpiresAt = data.ExpiresAt.UTC()
	s.oidcStates[state] = data
	observeMapPeak(len(s.oidcStates), &s.peakOIDCStates)
	return nil
}

func (s *Store) ConsumeOIDCState(ctx context.Context, state string) (store.OIDCState, bool, error) {
	if err := checkCtx(ctx); err != nil {
		return store.OIDCState{}, false, err
	}
	if strings.TrimSpace(state) == "" {
		return store.OIDCState{}, false, nil
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	data, ok := s.oidcStates[state]
	if !ok {
		return store.OIDCState{}, false, nil
	}
	observeMapPeak(len(s.oidcStates), &s.peakOIDCStates)
	delete(s.oidcStates, state)
	if !data.ExpiresAt.After(time.Now().UTC()) {
		return store.OIDCState{}, false, nil
	}
	return data, true, nil
}

func (s *Store) SaveSSETicket(ctx context.Context, ticketHash string, t store.SSETicket) error {
	if err := checkCtx(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(ticketHash) == "" || strings.TrimSpace(t.Username) == "" {
		return store.ErrValidation
	}
	now := time.Now().UTC()
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if _, exists := s.sseTickets[ticketHash]; !exists {
		observeMapPeak(len(s.sseTickets), &s.peakSSETickets)
		evictBoundedMap(s.sseTickets, maxSSETickets, now, func(v store.SSETicket) time.Time { return v.ExpiresAt })
	}
	t.ExpiresAt = t.ExpiresAt.UTC()
	if !t.SessionExp.IsZero() {
		t.SessionExp = t.SessionExp.UTC()
	}
	s.sseTickets[ticketHash] = t
	observeMapPeak(len(s.sseTickets), &s.peakSSETickets)
	return nil
}

func (s *Store) ConsumeSSETicket(ctx context.Context, ticketHash string) (store.SSETicket, bool, error) {
	if err := checkCtx(ctx); err != nil {
		return store.SSETicket{}, false, err
	}
	if strings.TrimSpace(ticketHash) == "" {
		return store.SSETicket{}, false, nil
	}
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	t, ok := s.sseTickets[ticketHash]
	if !ok {
		return store.SSETicket{}, false, nil
	}
	observeMapPeak(len(s.sseTickets), &s.peakSSETickets)
	delete(s.sseTickets, ticketHash)
	if !t.ExpiresAt.After(time.Now().UTC()) {
		return store.SSETicket{}, false, nil
	}
	return t, true, nil
}
