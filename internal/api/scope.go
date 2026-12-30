// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

const scopeKey ctxKey = "contact_scope"

// scoped wraps the routes that tell something about hosts, services or contacts: their handler
// must limit its answer to scopeOf.
func (s *Server) scoped(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(s.withScope(next))
}

// scopedRole is scoped for the routes that also require one of the roles.
func (s *Server) scopedRole(roles []string, next http.HandlerFunc) http.HandlerFunc {
	return s.requireRole(roles, s.withScope(next))
}

// unscoped wraps the routes that answer the same to every contact, since they tell nothing about
// hosts, services or contacts.
func (s *Server) unscoped(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(next)
}

func (s *Server) withScope(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := s.resolveScope(r.Context(), currentClaims(r))
		if err != nil {
			s.writeBadGatewayError(w, r, "failed to resolve contact visibility scope", err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), scopeKey, scope)))
	}
}

// scopeOf returns what the caller may see and command: nothing when the route did not resolve it.
func scopeOf(r *http.Request) *catalog.Scope {
	scope, ok := r.Context().Value(scopeKey).(*catalog.Scope)
	if !ok {
		return &catalog.Scope{}
	}
	return scope
}

// resolveScope returns what a user may see and command: everything for administrators and for the
// users no contact is assigned to.
func (s *Server) resolveScope(ctx context.Context, claims *Claims) (*catalog.Scope, error) {
	if claims == nil {
		return &catalog.Scope{}, nil
	}
	if isAdminRole(claims.Role) {
		return catalog.Everything(), nil
	}
	contact, err := s.contactOf(ctx, claims)
	if err != nil {
		return nil, err
	}
	if contact == "" {
		return catalog.Everything(), nil
	}
	cat, err := s.configCatalog(ctx)
	if err != nil {
		return nil, err
	}
	return cat.ScopeFor(contact), nil
}

// refreshScope resolves again the scope of a user who stays connected. The current one stays in
// use when that fails.
func (s *Server) refreshScope(ctx context.Context, claims *Claims, current *catalog.Scope) (*catalog.Scope, error) {
	scope, err := s.resolveScope(ctx, claims)
	if err != nil {
		return current, err
	}
	return scope, nil
}

// contactOf returns the contact assigned to a user. The user database prevails over the session,
// which may be older.
func (s *Server) contactOf(ctx context.Context, claims *Claims) (string, error) {
	if s.authStore != nil && claims.Sub > 0 {
		u, err := s.authStore.GetUserByID(ctx, claims.Sub)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return "", err
		case u != nil:
			return strings.TrimSpace(u.ContactName), nil
		}
	}
	return strings.TrimSpace(claims.ContactName), nil
}

// configCatalog returns the configuration in force: an empty one, in which no contact sees
// anything, when the API runs without a Broker.
func (s *Server) configCatalog(ctx context.Context) (*catalog.Catalog, error) {
	if s.config == nil {
		return &catalog.Catalog{}, nil
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.catalog, nil
}

// inScope keeps the items about hosts and services within reach.
func inScope[T any](scope *catalog.Scope, items []T, about func(*T) (domain.ObjectType, string, string)) []T {
	if scope.Unrestricted() {
		return items
	}
	kept := make([]T, 0, len(items))
	for i := range items {
		if scope.Allows(about(&items[i])) {
			kept = append(kept, items[i])
		}
	}
	return kept
}

func hostsInScope(scope *catalog.Scope, items []domain.HostStatus) []domain.HostStatus {
	return inScope(scope, items, func(h *domain.HostStatus) (domain.ObjectType, string, string) {
		return domain.ObjectHost, h.Name, ""
	})
}

func servicesInScope(scope *catalog.Scope, items []domain.ServiceStatus) []domain.ServiceStatus {
	return inScope(scope, items, func(s *domain.ServiceStatus) (domain.ObjectType, string, string) {
		return domain.ObjectService, s.HostName, s.Description
	})
}

func problemsInScope(scope *catalog.Scope, items []store.ProblemSummary) []store.ProblemSummary {
	return inScope(scope, items, func(p *store.ProblemSummary) (domain.ObjectType, string, string) {
		return p.ObjectType, p.HostName, p.ServiceDesc
	})
}

func downtimesInScope(scope *catalog.Scope, items []domain.Downtime) []domain.Downtime {
	return inScope(scope, items, func(d *domain.Downtime) (domain.ObjectType, string, string) {
		return d.ObjectType, d.HostName, d.ServiceDesc
	})
}

func commentsInScope(scope *catalog.Scope, items []domain.Comment) []domain.Comment {
	return inScope(scope, items, func(c *domain.Comment) (domain.ObjectType, string, string) {
		return c.ObjectType, c.HostName, c.ServiceDesc
	})
}

func acknowledgementsInScope(scope *catalog.Scope, items []domain.Acknowledgement) []domain.Acknowledgement {
	return inScope(scope, items, func(a *domain.Acknowledgement) (domain.ObjectType, string, string) {
		return a.ObjectType, a.HostName, a.ServiceDesc
	})
}

// contactDowntimesInScope keeps the downtimes of the contact itself.
func contactDowntimesInScope(scope *catalog.Scope, items []domain.ContactDowntime) []domain.ContactDowntime {
	if scope.Unrestricted() {
		return items
	}
	return slices.DeleteFunc(slices.Clone(items), func(d domain.ContactDowntime) bool {
		return scope.Contact() == "" || d.ContactName != scope.Contact()
	})
}

// errOutOfScope reports a command on something the caller may not see.
var errOutOfScope = errors.New("target is outside your contact scope")

// authorize tells whether the caller may send a command. The commands that remove a comment or a
// downtime may only give its reference: they are completed with the object it belongs to, which
// decides.
func (s *Server) authorize(ctx context.Context, scope *catalog.Scope, cmd *domain.ExternalCommand) error {
	if scope.Unrestricted() {
		return nil
	}
	switch cmd.Kind {
	case domain.CmdDeleteComment:
		if s.opStore == nil {
			return errOutOfScope
		}
		comments, err := s.opStore.ListComments(ctx, cmd.HostName, cmd.ServiceDesc)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(comments, func(c domain.Comment) bool {
			return domain.Designates(cmd.TargetID, c.ID, c.Number())
		})
		if i < 0 {
			return errOutOfScope
		}
		cmd.ObjectType, cmd.HostName, cmd.ServiceDesc = comments[i].ObjectType, comments[i].HostName, comments[i].ServiceDesc
	case domain.CmdCancelDowntime:
		if s.opStore == nil {
			return errOutOfScope
		}
		downtimes, err := s.opStore.ListDowntimes(ctx, cmd.HostName, cmd.ServiceDesc, false)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(downtimes, func(d domain.Downtime) bool {
			return domain.Designates(cmd.TargetID, d.ID, d.Number())
		})
		if i < 0 {
			return errOutOfScope
		}
		cmd.ObjectType, cmd.HostName, cmd.ServiceDesc = downtimes[i].ObjectType, downtimes[i].HostName, downtimes[i].ServiceDesc
	case domain.CmdCancelContactDowntime:
		if s.contactDTStore == nil || scope.Contact() == "" {
			return errOutOfScope
		}
		own, err := s.contactDTStore.ListContactDowntimes(ctx, scope.Contact(), false)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(own, func(d domain.ContactDowntime) bool {
			return domain.Designates(cmd.TargetID, d.ID, d.Number())
		}) {
			return errOutOfScope
		}
		return nil
	default:
	}
	if !scope.AllowsCommand(*cmd) {
		return errOutOfScope
	}
	return nil
}

// eventInScope reports whether an event of the live stream may be sent to the caller. Events that
// do not tell what they are about are held back.
func eventInScope(scope *catalog.Scope, eventType string, raw []byte) bool {
	if scope.Unrestricted() {
		return true
	}
	kind := domain.BrokType(eventType)
	switch kind {
	case domain.BrokInitialSync, domain.BrokDaemonStatus, domain.BrokConfigSnapshot, resyncObjectEvent:
		return true // about the installation, not about what it monitors
	default:
	}
	var event struct {
		Data struct {
			Name        string            `json:"name"`
			HostName    string            `json:"host_name"`
			Description string            `json:"description"`
			ServiceDesc string            `json:"service_desc"`
			ObjectType  domain.ObjectType `json:"object_type"`
			ContactName string            `json:"contact_name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return false
	}
	d := &event.Data
	switch kind {
	case domain.BrokHostStatus:
		return scope.AllowsHost(d.Name)
	case domain.BrokServiceStatus:
		return scope.AllowsService(d.HostName, d.Description)
	case domain.BrokStateHistory, domain.BrokPerfdata, domain.BrokDowntime, domain.BrokAcknowledgement,
		domain.BrokComment, domain.BrokNotification, domain.BrokRuntimeOverride:
		return scope.Allows(d.ObjectType, d.HostName, d.ServiceDesc)
	case domain.BrokContactDowntime:
		return d.ContactName != "" && d.ContactName == scope.Contact()
	default:
		return false
	}
}
