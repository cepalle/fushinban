// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/extcmd"
	"github.com/cepalle/fushinban/internal/nagcgi"
	"github.com/cepalle/fushinban/internal/nagfmt"
)

type nagiosPage func(context.Context, *nagcgi.Site, nagcgi.Options) (*nagcgi.Page, error)

// atPresent is a page that only tells about the present.
func atPresent(render func(*nagcgi.Site, nagcgi.Options) (*nagcgi.Page, error)) nagiosPage {
	return func(_ context.Context, site *nagcgi.Site, o nagcgi.Options) (*nagcgi.Page, error) {
		return render(site, o)
	}
}

// overTime is a page that tells about the past too.
func overTime(render func(*nagcgi.Site, context.Context, nagcgi.Options) (*nagcgi.Page, error)) nagiosPage {
	return func(ctx context.Context, site *nagcgi.Site, o nagcgi.Options) (*nagcgi.Page, error) {
		return render(site, ctx, o)
	}
}

func (s *Server) nagiosPages() map[string]nagiosPage {
	return map[string]nagiosPage{
		"avail.cgi":         overTime((*nagcgi.Site).Avail),
		"config.cgi":        s.configurationPage,
		"extinfo.cgi":       atPresent((*nagcgi.Site).ExtInfo),
		"histogram.cgi":     overTime((*nagcgi.Site).Histogram),
		"history.cgi":       overTime((*nagcgi.Site).AlertHistory),
		"notifications.cgi": overTime((*nagcgi.Site).Notifications),
		"outages.cgi":       atPresent((*nagcgi.Site).Outages),
		"showlog.cgi":       overTime((*nagcgi.Site).ShowLog),
		"status.cgi":        atPresent((*nagcgi.Site).Status),
		"statusmap.cgi":     atPresent((*nagcgi.Site).StatusMap),
		"statuswml.cgi":     atPresent((*nagcgi.Site).StatusWML),
		"statuswrl.cgi":     atPresent((*nagcgi.Site).StatusWorld),
		"summary.cgi":       overTime((*nagcgi.Site).Summary),
		"tac.cgi":           atPresent((*nagcgi.Site).Tac),
		"trends.cgi":        overTime((*nagcgi.Site).Trends),
	}
}

// nagiosRoutes serves the CGIs of Nagios at the two addresses that they usually have. They take
// their options from forms too.
func (s *Server) nagiosRoutes(m *http.ServeMux) {
	for _, dir := range []string{"/cgi-bin/", "/nagios/cgi-bin/"} {
		both := func(name string, h http.HandlerFunc) {
			m.HandleFunc("GET "+dir+name, h)
			m.HandleFunc("POST "+dir+name, h)
		}
		for _, cgi := range []*nagiosCGI{statusJSON, objectJSON, archiveJSON} {
			m.HandleFunc("POST "+dir+cgi.name, s.nagiosJSON(cgi))
		}
		for name, render := range s.nagiosPages() {
			both(name, s.cgiLimiter.Middleware(s.cgiAuth(s.handleNagiosPage(name, render))))
		}
		both("cmd.cgi", s.commandLimiter.Middleware(s.cgiAuth(s.handleCommandPage)))
	}
	index := http.RedirectHandler("/nagios/cgi-bin/tac.cgi", http.StatusFound)
	m.Handle("GET /nagios", index)
	m.Handle("GET /nagios/{$}", index)
	m.HandleFunc("GET /nagios/{path...}", s.handleNagiosFile)
}

func (s *Server) nagiosJSON(cgi *nagiosCGI) http.HandlerFunc {
	return s.cgiLimiter.Middleware(s.cgiAuth(s.handleNagiosCGI(cgi)))
}

const maxNagiosForm = 1 << 20

// nagiosOptions reads the options of a page from its address and from the form sent to it.
func nagiosOptions(w http.ResponseWriter, r *http.Request) (nagcgi.Options, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxNagiosForm)
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil && kind == "multipart/form-data" {
		if err := r.ParseMultipartForm(maxNagiosForm); err != nil {
			return nil, err
		}
	}
	return nagcgi.Options(r.Form), nil
}

func (s *Server) handleNagiosPage(name string, render nagiosPage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		o, err := nagiosOptions(w, r)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_form", "the form could not be read")
			return
		}
		site, err := s.nagiosSite(r, onlyHost(name, o))
		if err != nil {
			s.writeBadGatewayError(w, r, "read the state for a page of Nagios failed", err)
			return
		}
		page, err := render(r.Context(), site, o)
		switch {
		case errors.Is(err, nagcgi.ErrNoHistory):
			writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", err.Error())
		case err != nil:
			s.writeInternalError(w, r, name+" failed", err)
		default:
			writeNagiosPage(w, http.StatusOK, page)
		}
	}
}

func writeNagiosPage(w http.ResponseWriter, status int, page *nagcgi.Page) {
	h := w.Header()
	h.Set("Content-Type", page.ContentType)
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	// The forms of the pages must tell where they come from.
	h.Set("Referrer-Policy", "same-origin")
	if page.Refresh > 0 {
		h.Set("Refresh", strconv.Itoa(int(page.Refresh.Seconds())))
	}
	if page.FileName != "" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": page.FileName}))
	}
	h.Set("Content-Length", strconv.Itoa(len(page.Body)))
	w.WriteHeader(status)
	_, _ = w.Write(page.Body) //nolint:errcheck // the client is gone
}

// onlyHost returns the host that a page is about, so that the others are not read, or "" when it
// shows several.
func onlyHost(name string, o nagcgi.Options) string {
	host := o.Get("host")
	if host == "all" || o.Get("hostgroup") != "" || o.Get("servicegroup") != "" || o.Get("contact") != "" {
		return ""
	}
	switch name {
	case "avail.cgi", "cmd.cgi", "histogram.cgi", "history.cgi", "notifications.cgi", "trends.cgi":
		return host
	case "extinfo.cgi":
		if kind := o.Get("type"); kind == "1" || kind == "2" {
			return host
		}
	}
	return ""
}

// nagiosSite gathers what the pages tell about, for the caller. host limits it to one.
func (s *Server) nagiosSite(r *http.Request, host string) (*nagcgi.Site, error) {
	ctx, scope, role, access := r.Context(), scopeOf(r), currentRole(r), cgiAccessOf(r)
	if s.store == nil {
		return nil, errors.New("store is not initialized")
	}
	if s.config == nil {
		return nil, errBrokerNotConfigured
	}
	snap, err := s.getConfigSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := snap.objectSettings()
	if err != nil {
		return nil, err
	}
	var whole *domain.RetentionSnapshot
	if host != "" {
		one, err := s.store.LoadRetention(ctx, []string{host})
		if err != nil {
			return nil, err
		}
		whole = &one
	} else if whole, err = s.cgiState.load(ctx, s.store.LoadRetentionSidecar); err != nil {
		return nil, err
	}
	global := snap.catalog.Settings()
	now := time.Now()
	if s.nowFunc != nil {
		now = s.nowFunc()
	}
	if zone, err := time.LoadLocation(global.UseTimezone); err == nil && global.UseTimezone != "" {
		now = now.In(zone)
	}
	started, version := s.programIdentity(ctx)
	site := &nagcgi.Site{
		Config: access.config, Now: now, DateFormat: global.DateFormat, LogRotation: global.LogRotationMethod,
		User: currentActor(r), Rights: access.rights, Version: version, Started: started, Scope: scope,
		Program: snap.catalog.ProgramSettings(whole.Overrides),
		State: &nagfmt.State{
			Version: version, Now: now, StartedAt: started, Catalog: snap.catalog, Settings: settings,
			RetentionSnapshot: visibleState(whole, scope, role),
		},
	}
	if s.historyStore != nil && s.stateStore != nil && s.opStore != nil {
		site.History = cgiHistory{s, scope, role}
	}
	site.Prepare()
	return site, nil
}

// visibleState returns what a user may see of the state, which it does not change.
func visibleState(whole *domain.RetentionSnapshot, scope *catalog.Scope, role string) domain.RetentionSnapshot {
	out := *whole
	out.HostLongSidecars, out.ServiceLongSidecars, out.ContactDowntimes = nil, nil, nil
	if !scope.Unrestricted() {
		out.Hosts = kept(whole.Hosts, func(h *domain.HostStatus) bool { return scope.AllowsHost(h.Name) })
		out.Services = kept(whole.Services, func(v *domain.ServiceStatus) bool { return scope.AllowsService(v.HostName, v.Description) })
		out.Downtimes = kept(whole.Downtimes, func(d *domain.Downtime) bool { return scope.Allows(d.ObjectType, d.HostName, d.ServiceDesc) })
		out.Acknowledgements = kept(whole.Acknowledgements, func(a *domain.Acknowledgement) bool {
			return scope.Allows(a.ObjectType, a.HostName, a.ServiceDesc)
		})
		out.Comments = kept(whole.Comments, func(c *domain.Comment) bool { return scope.Allows(c.ObjectType, c.HostName, c.ServiceDesc) })
	}
	out.Hosts, out.Services = redactHostsForRole(out.Hosts, role), redactServicesForRole(out.Services, role)
	out.Downtimes, out.Comments = redactDowntimesForRole(out.Downtimes, role), redactCommentsForRole(out.Comments, role)
	out.Acknowledgements = redactAcknowledgementsForRole(out.Acknowledgements, role)
	return out
}

func kept[T any](items []T, keeps func(*T) bool) []T {
	var out []T
	for i := range items {
		if keeps(&items[i]) {
			out = append(out, items[i])
		}
	}
	return out
}

// cgiStateTTL is how old what the pages tell can be. Nagios itself writes its state every ten
// seconds by default.
const cgiStateTTL = 5 * time.Second

// cgiStateCache keeps the state of all the hosts for the pages asked for at the same time, and
// forgets it after that: it can be large. A generation counter ensures an invalidation triggered
// by a command cannot be overwritten by an older in-flight snapshot load.
type cgiStateCache struct {
	flight singleflight.Group
	mu     sync.Mutex
	gen    uint64
	state  *domain.RetentionSnapshot
}

func (c *cgiStateCache) load(ctx context.Context, read func(context.Context, []string) (domain.RetentionSnapshot, error)) (*domain.RetentionSnapshot, error) {
	c.mu.Lock()
	state := c.state
	startGen := c.gen
	c.mu.Unlock()
	if state != nil {
		return state, nil
	}
	loaded := c.flight.DoChan("state", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightQueryTimeout)
		defer cancel()
		snapshot, err := read(ctx, nil)
		if err != nil {
			return nil, err
		}
		nagcgi.Sort(&snapshot)
		c.mu.Lock()
		if c.gen == startGen {
			c.state = &snapshot
			gen := c.gen
			time.AfterFunc(cgiStateTTL, func() { c.forgetIf(gen) })
		}
		c.mu.Unlock()
		return &snapshot, nil
	})
	select {
	case res := <-loaded:
		if res.Err != nil {
			return nil, res.Err
		}
		state, _ := res.Val.(*domain.RetentionSnapshot)
		return state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cgiStateCache) forget() {
	c.mu.Lock()
	c.gen++
	c.state = nil
	c.mu.Unlock()
	c.flight.Forget("state")
}

func (c *cgiStateCache) forgetIf(gen uint64) {
	c.mu.Lock()
	if c.gen == gen {
		c.state = nil
	}
	c.mu.Unlock()
}

// configurationPage renders config.cgi, from the configuration without the secrets that are not
// for the role of the caller.
func (s *Server) configurationPage(ctx context.Context, site *nagcgi.Site, o nagcgi.Options) (*nagcgi.Page, error) {
	objects := &catalog.Objects{}
	if o.Get("type") != "" && site.Rights.ConfigurationSee {
		snap, err := s.getConfigSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		claims, _ := ctx.Value(claimsKey).(*Claims)
		role := ""
		if claims != nil {
			role = claims.Role
		}
		body, err := snap.visibleTo(role, catalog.Everything())
		if err != nil {
			return nil, err
		}
		if objects, err = catalog.ParseObjects(body); err != nil {
			return nil, err
		}
	}
	return site.Configuration(o, objects)
}

var (
	errCGIReadOnly = errors.New("you are not allowed to send commands")
	errCGIProgram  = errors.New("you are not allowed to send commands about the whole installation")
)

// handleCommandPage is cmd.cgi: the form of a command, then what became of it once sent.
func (s *Server) handleCommandPage(w http.ResponseWriter, r *http.Request) {
	o, err := nagiosOptions(w, r)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_form", "the form could not be read")
		return
	}
	site, err := s.nagiosSite(r, onlyHost("cmd.cgi", o))
	if err != nil {
		s.writeBadGatewayError(w, r, "read the state for a page of Nagios failed", err)
		return
	}
	const commit = 2
	// Following a link must never send a command, whatever the page that has it.
	sends := o.Int("cmd_mod", 0) == commit && r.Method == http.MethodPost
	status, page := http.StatusOK, (*nagcgi.Page)(nil)
	if sends {
		if err = s.runNagiosForm(r, site, o); err == nil {
			page, err = site.CommandSent(o)
		} else {
			var displayErr error
			status, displayErr = commandErrorResponse(err)
			page, err = site.CommandFailed(o, displayErr)
		}
	} else if page, err = site.CommandForm(o); nagcgi.IsUsageError(err) {
		status = http.StatusBadRequest
		page, err = site.CommandFailed(o, err)
	}
	if err != nil {
		s.writeInternalError(w, r, "cmd.cgi failed", err)
		return
	}
	writeNagiosPage(w, status, page)
}

func commandErrorResponse(err error) (int, error) {
	switch {
	case errors.Is(err, errCGIReadOnly), errors.Is(err, errCGIProgram):
		return http.StatusForbidden, err
	case nagcgi.IsUsageError(err):
		return http.StatusBadRequest, err
	}
	if status, _, detail, handled := classifyCommandError(err, err.Error()); handled {
		return status, errors.New(detail)
	}
	return http.StatusBadGateway, err
}

// runNagiosForm sends the commands that a form asks for, on behalf of the caller.
func (s *Server) runNagiosForm(r *http.Request, site *nagcgi.Site, o nagcgi.Options) error {
	access, actor := cgiAccessOf(r), currentActor(r)
	if access.rights.ReadOnly {
		return errCGIReadOnly
	}
	lines, err := site.Commands(o)
	if err != nil {
		return err
	}
	orders := make([]bool, len(lines)) // whether each is about the whole installation
	cmds := make([]domain.ExternalCommand, len(lines))
	for i, line := range lines {
		cmd, err := extcmd.ParseExternalCommand(line, actor)
		if err != nil {
			return errors.Join(errInvalidCommand, err)
		}
		cmds[i] = cmd.Normalize()
		if orders[i] = cmds[i].AboutProgram(); orders[i] && !access.rights.SystemCommands {
			return errCGIProgram
		}
	}
	for i, line := range lines {
		ctx, scope := r.Context(), access.commands
		if orders[i] && access.program && cmds[i].Kind != domain.CmdChangeAttribute && cmds[i].Kind != domain.CmdChangeModifiedAttributes { // cgi.cfg lets them do program control without granting CHANGE_* attribute overrides
			claims := *currentClaims(r)
			claims.Role = "admin"
			ctx, scope = context.WithValue(ctx, claimsKey, &claims), catalog.Everything()
		}
		if _, err := s.runRawCommand(ctx, scope, actor, line); err != nil {
			return err
		}
	}
	return nil
}

// nagiosFiles are the directories of Nagios that hold what its pages show.
var nagiosFiles = []string{"images", "media", "stylesheets"}

// handleNagiosFile serves the images, sounds and style sheets of the pages: those of the
// installation of Nagios that cgi.cfg names, or else those built in.
func (s *Server) handleNagiosFile(w http.ResponseWriter, r *http.Request) {
	name := path.Clean(r.PathValue("path"))
	config, err := s.cgiConfig.load()
	if err != nil {
		s.writeInternalError(w, r, "read cgi.cfg failed", err)
		return
	}
	dir, _, _ := strings.Cut(name, "/")
	if config.HTMLPath != "" && (slices.Contains(nagiosFiles, dir) || config.WorldInclude != "" && name == path.Base(config.WorldInclude)) {
		if served := serveInside(w, r, config.HTMLPath, name); served {
			return
		}
	}
	contentType, body, known := nagcgi.Static(name)
	if !known {
		writeProblemReq(w, r, http.StatusNotFound, "not_found", "there is no such file")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(body) //nolint:errcheck // the client is gone
}

// serveInside serves a file of a directory that no link leads out of.
func serveInside(w http.ResponseWriter, r *http.Request, dir, name string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Mode()&fs.ModeType != 0 {
		return false
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeContent(w, r, name, info.ModTime(), file)
	return true
}
