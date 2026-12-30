// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

type nagiosJSONResult struct {
	QueryTime      int64  `json:"query_time"`
	CGI            string `json:"cgi"`
	User           string `json:"user"`
	Query          string `json:"query"`
	QueryStatus    string `json:"query_status"`
	ProgramStart   int64  `json:"program_start"`
	LastDataUpdate int64  `json:"last_data_update"`
	TypeCode       int    `json:"type_code"`
	TypeText       string `json:"type_text"`
	Message        string `json:"message"`
}

type nagiosJSONEnvelope struct {
	FormatVersion int              `json:"format_version"`
	Result        nagiosJSONResult `json:"result"`
	Data          any              `json:"data"`
}

func writeNagiosJSON(w http.ResponseWriter, r *http.Request, cgi, query string, status, typeCode int, typeText, msg string, data any) {
	nowMs := time.Now().UTC().UnixMilli()
	user := ""
	if claims := currentClaims(r); claims != nil {
		user = claims.Username
	}
	if data == nil {
		data = map[string]any{}
	}
	writeJSON(w, status, nagiosJSONEnvelope{
		FormatVersion: 1,
		Result: nagiosJSONResult{
			QueryTime:      nowMs,
			CGI:            cgi,
			User:           user,
			Query:          query,
			QueryStatus:    "released",
			ProgramStart:   nowMs,
			LastDataUpdate: nowMs,
			TypeCode:       typeCode,
			TypeText:       typeText,
			Message:        msg,
		},
		Data: data,
	})
}

func nagiosCGIError(w http.ResponseWriter, r *http.Request, cgi, query string, status int, msg string) {
	writeNagiosJSON(w, r, cgi, query, status, 2, "Bad Request", msg, map[string]any{})
}

func (s *Server) handleStatusJSONCGI(w http.ResponseWriter, r *http.Request) {
	const cgi = "statusjson.cgi"
	q := r.URL.Query()
	query := strings.ToLower(strings.TrimSpace(q.Get("query")))
	if query == "" {
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "missing required query parameter")
		return
	}
	if s.stateStore == nil || s.opStore == nil {
		writeNagiosJSON(w, r, cgi, query, http.StatusServiceUnavailable, 3, "Service Unavailable", "store not initialized", nil)
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	details := strings.EqualFold(q.Get("details"), "true") || q.Get("details") == "1"
	hostName := strings.TrimSpace(q.Get("hostname"))
	serviceDesc := strings.TrimSpace(q.Get("servicedescription"))
	hostGroup := strings.TrimSpace(q.Get("hostgroup"))
	serviceGroup := strings.TrimSpace(q.Get("servicegroup"))

	switch query {
	case "hostcount":
		hf := store.HostFilter{HostGroup: hostGroup, OmitLongOutput: true}
		if scope != nil {
			hf.AllowedHosts = scope.AllowedHosts
		}
		hosts, err := s.stateStore.ListHosts(r.Context(), hf)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query hosts", nil)
			return
		}
		counts := map[string]int{"up": 0, "down": 0, "unreachable": 0, "pending": 0}
		for _, h := range hosts {
			counts[strings.ToLower(h.State.String())]++
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"count": counts})

	case "hostlist":
		hf := store.HostFilter{HostGroup: hostGroup, OmitLongOutput: !details}
		if scope != nil {
			hf.AllowedHosts = scope.AllowedHosts
		}
		hosts, err := s.stateStore.ListHosts(r.Context(), hf)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query hosts", nil)
			return
		}
		hosts = redactHostsForRole(hosts, role)
		out := make(map[string]any, len(hosts))
		for _, h := range hosts {
			if details {
				out[h.Name] = h
			} else {
				out[h.Name] = strings.ToLower(h.State.String())
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"hostlist": out})

	case "host":
		if hostName == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "hostname parameter is required")
			return
		}
		if scope != nil && !scope.allowsHost(hostName) {
			writeNagiosJSON(w, r, cgi, query, http.StatusForbidden, 2, "Forbidden", "host is outside your contact scope", nil)
			return
		}
		h, err := s.stateStore.GetHost(r.Context(), hostName)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "host not found", nil)
			return
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"host": redactHostForRole(*h, role)})

	case "servicecount":
		sf := store.ServiceFilter{HostName: hostName, ServiceGroup: serviceGroup, OmitLongOutput: true}
		if scope != nil {
			sf.AllowedHosts = []string{}
			sf.AllowedServices = scope.AllowedServices
		}
		svcs, err := s.stateStore.ListServices(r.Context(), sf)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query services", nil)
			return
		}
		counts := map[string]int{"ok": 0, "warning": 0, "critical": 0, "unknown": 0, "pending": 0}
		for _, svc := range svcs {
			counts[strings.ToLower(svc.State.String())]++
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"count": counts})

	case "servicelist":
		sf := store.ServiceFilter{HostName: hostName, ServiceGroup: serviceGroup, OmitLongOutput: !details}
		if scope != nil {
			sf.AllowedHosts = []string{}
			sf.AllowedServices = scope.AllowedServices
		}
		svcs, err := s.stateStore.ListServices(r.Context(), sf)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query services", nil)
			return
		}
		svcs = redactServicesForRole(svcs, role)
		byHost := make(map[string]map[string]any)
		for _, svc := range svcs {
			if byHost[svc.HostName] == nil {
				byHost[svc.HostName] = make(map[string]any)
			}
			if details {
				byHost[svc.HostName][svc.Description] = svc
			} else {
				byHost[svc.HostName][svc.Description] = strings.ToLower(svc.State.String())
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"servicelist": byHost})

	case "service":
		if hostName == "" || serviceDesc == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "hostname and servicedescription parameters are required")
			return
		}
		if scope != nil && !scope.allowsService(hostName, serviceDesc) {
			writeNagiosJSON(w, r, cgi, query, http.StatusForbidden, 2, "Forbidden", "service is outside your contact scope", nil)
			return
		}
		svc, err := s.stateStore.GetService(r.Context(), hostName, serviceDesc)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "service not found", nil)
			return
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"service": redactServiceForRole(*svc, role)})

	case "commentcount", "commentlist", "comment":
		cmts, err := s.opStore.ListComments(r.Context(), hostName, serviceDesc)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query comments", nil)
			return
		}
		if scope != nil {
			filtered := make([]domain.Comment, 0, len(cmts))
			for _, c := range cmts {
				if scope.allowsTarget(c.ObjectType, c.HostName, c.ServiceDesc) {
					filtered = append(filtered, c)
				}
			}
			cmts = filtered
		}
		cmts = redactCommentsForRole(cmts, role)
		if query == "commentcount" {
			writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"count": len(cmts)})
			return
		}
		if query == "comment" {
			id := strings.TrimSpace(q.Get("commentid"))
			if id == "" {
				nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "commentid parameter is required")
				return
			}
			for _, c := range cmts {
				if c.ID == id {
					writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"comment": c})
					return
				}
			}
			writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "comment not found", nil)
			return
		}
		out := make(map[string]any, len(cmts))
		for _, c := range cmts {
			if details {
				out[c.ID] = c
			} else {
				out[c.ID] = c.Content
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"commentlist": out})

	case "downtimecount", "downtimelist", "downtime":
		activeOnly := strings.EqualFold(q.Get("active"), "true") || q.Get("active") == "1"
		dts, err := s.opStore.ListDowntimes(r.Context(), hostName, serviceDesc, activeOnly)
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query downtimes", nil)
			return
		}
		if scope != nil {
			filtered := make([]domain.Downtime, 0, len(dts))
			for _, dt := range dts {
				if scope.allowsTarget(dt.ObjectType, dt.HostName, dt.ServiceDesc) {
					filtered = append(filtered, dt)
				}
			}
			dts = filtered
		}
		dts = redactDowntimesForRole(dts, role)
		if query == "downtimecount" {
			writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"count": len(dts)})
			return
		}
		if query == "downtime" {
			id := strings.TrimSpace(q.Get("downtimeid"))
			if id == "" {
				nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "downtimeid parameter is required")
				return
			}
			for _, dt := range dts {
				if dt.ID == id {
					writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"downtime": dt})
					return
				}
			}
			writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "downtime not found", nil)
			return
		}
		out := make(map[string]any, len(dts))
		for _, dt := range dts {
			if details {
				out[dt.ID] = dt
			} else {
				out[dt.ID] = dt.Comment
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"downtimelist": out})

	case "programstatus":
		ov, err := s.getOverviewSingleflight(r.Context())
		if err != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query program status", nil)
			return
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{
			"programstatus": map[string]any{
				"total_hosts":        ov.TotalHosts,
				"total_services":     ov.TotalServices,
				"root_problems":      ov.RootProblems,
				"unhandled_problems": ov.UnhandledProblems,
				"daemons_healthy":    ov.DaemonsHealthy,
				"daemons_total":      ov.DaemonsTotal,
				"storage_backend":    ov.StorageBackend,
			},
		})

	case "performancedata":
		if hostName == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "hostname parameter is required")
			return
		}
		if scope != nil && !scope.allowsTarget(domain.ObjectHost, hostName, serviceDesc) {
			writeNagiosJSON(w, r, cgi, query, http.StatusForbidden, 2, "Forbidden", "target is outside your contact scope", nil)
			return
		}
		var perfRaw string
		if serviceDesc != "" {
			svc, err := s.stateStore.GetService(r.Context(), hostName, serviceDesc)
			if err != nil {
				writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "service not found", nil)
				return
			}
			perfRaw = redactServiceForRole(*svc, role).PerfdataRaw
		} else {
			h, err := s.stateStore.GetHost(r.Context(), hostName)
			if err != nil {
				writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "host not found", nil)
				return
			}
			perfRaw = redactHostForRole(*h, role).PerfdataRaw
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{
			"performancedata": map[string]any{
				"host_name":    hostName,
				"service_desc": serviceDesc,
				"raw":          perfRaw,
			},
		})

	default:
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "unsupported query parameter: "+query)
	}
}

func (s *Server) handleObjectJSONCGI(w http.ResponseWriter, r *http.Request) {
	const cgi = "objectjson.cgi"
	q := r.URL.Query()
	query := strings.ToLower(strings.TrimSpace(q.Get("query")))
	if query == "" {
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "missing required query parameter")
		return
	}
	if s.config == nil {
		writeNagiosJSON(w, r, cgi, query, http.StatusServiceUnavailable, 3, "Service Unavailable", "broker config unavailable", nil)
		return
	}
	snap, err := s.getConfigSnapshot(r.Context())
	if err != nil {
		writeNagiosJSON(w, r, cgi, query, http.StatusBadGateway, 3, "Error", "failed to load config snapshot", nil)
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	details := strings.EqualFold(q.Get("details"), "true") || q.Get("details") == "1"

	var raw map[string]any
	if err := json.Unmarshal(snap.adminBody, &raw); err != nil {
		writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to decode config snapshot", nil)
		return
	}

	hostGroups := decodeConfigSlice[domain.HostGroup](raw["host_groups"])
	serviceGroups := decodeConfigSlice[domain.ServiceGroup](raw["service_groups"])
	contacts := decodeConfigSlice[domain.Contact](raw["contacts"])
	contactGroups := decodeConfigSlice[domain.ContactGroup](raw["contact_groups"])
	commands := decodeConfigSlice[domain.Command](raw["commands"])
	timePeriods := decodeConfigSlice[domain.TimePeriod](raw["time_periods"])

	switch query {
	case "hostgrouplist":
		out := make(map[string]any, len(hostGroups))
		for _, g := range hostGroups {
			if scope != nil {
				kept := make([]string, 0, len(g.Members))
				for _, m := range g.Members {
					if scope.allowsHost(m) {
						kept = append(kept, m)
					}
				}
				g.Members = kept
			}
			if details {
				out[g.Name] = g
			} else {
				out[g.Name] = g.Alias
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"hostgrouplist": out})

	case "hostgroup":
		name := strings.TrimSpace(q.Get("hostgroup"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "hostgroup parameter is required")
			return
		}
		for _, g := range hostGroups {
			if g.Name == name {
				if scope != nil {
					kept := make([]string, 0, len(g.Members))
					for _, m := range g.Members {
						if scope.allowsHost(m) {
							kept = append(kept, m)
						}
					}
					g.Members = kept
				}
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"hostgroup": g})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "hostgroup not found", nil)

	case "servicegrouplist":
		out := make(map[string]any, len(serviceGroups))
		for _, g := range serviceGroups {
			if scope != nil {
				kept := make([]domain.ServiceKey, 0, len(g.Members))
				for _, m := range g.Members {
					if scope.allowsService(m.HostName, m.Description) {
						kept = append(kept, m)
					}
				}
				g.Members = kept
			}
			if details {
				out[g.Name] = g
			} else {
				out[g.Name] = g.Alias
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"servicegrouplist": out})

	case "servicegroup":
		name := strings.TrimSpace(q.Get("servicegroup"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "servicegroup parameter is required")
			return
		}
		for _, g := range serviceGroups {
			if g.Name == name {
				if scope != nil {
					kept := make([]domain.ServiceKey, 0, len(g.Members))
					for _, m := range g.Members {
						if scope.allowsService(m.HostName, m.Description) {
							kept = append(kept, m)
						}
					}
					g.Members = kept
				}
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"servicegroup": g})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "servicegroup not found", nil)

	case "contactlist":
		out := make(map[string]any, len(contacts))
		for _, c := range contacts {
			if scope != nil && !strings.EqualFold(c.Name, scope.ContactName) {
				continue
			}
			if !isAdminRole(role) {
				c.CustomVars = nil
			}
			if details {
				out[c.Name] = c
			} else {
				out[c.Name] = c.Alias
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"contactlist": out})

	case "contact":
		name := strings.TrimSpace(q.Get("contactname"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "contactname parameter is required")
			return
		}
		if scope != nil && !strings.EqualFold(name, scope.ContactName) {
			writeNagiosJSON(w, r, cgi, query, http.StatusForbidden, 2, "Forbidden", "contact is outside your scope", nil)
			return
		}
		for _, c := range contacts {
			if c.Name == name {
				if !isAdminRole(role) {
					c.CustomVars = nil
				}
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"contact": c})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "contact not found", nil)

	case "contactgrouplist":
		out := make(map[string]any, len(contactGroups))
		for _, g := range contactGroups {
			if details {
				out[g.Name] = g
			} else {
				out[g.Name] = g.Alias
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"contactgrouplist": out})

	case "contactgroup":
		name := strings.TrimSpace(q.Get("contactgroup"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "contactgroup parameter is required")
			return
		}
		for _, g := range contactGroups {
			if g.Name == name {
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"contactgroup": g})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "contactgroup not found", nil)

	case "commandlist":
		out := make(map[string]any, len(commands))
		for _, cmd := range commands {
			if !isAdminRole(role) {
				cmd.CommandLine = "[REDACTED]"
			}
			if details {
				out[cmd.Name] = cmd
			} else {
				out[cmd.Name] = cmd.Name
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"commandlist": out})

	case "command":
		name := strings.TrimSpace(q.Get("commandname"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "commandname parameter is required")
			return
		}
		for _, cmd := range commands {
			if cmd.Name == name {
				if !isAdminRole(role) {
					cmd.CommandLine = "[REDACTED]"
				}
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"command": cmd})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "command not found", nil)

	case "timeperiodlist":
		out := make(map[string]any, len(timePeriods))
		for _, tp := range timePeriods {
			if details {
				out[tp.Name] = tp
			} else {
				out[tp.Name] = tp.Alias
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"timeperiodlist": out})

	case "timeperiod":
		name := strings.TrimSpace(q.Get("timeperiodname"))
		if name == "" {
			nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "timeperiodname parameter is required")
			return
		}
		for _, tp := range timePeriods {
			if tp.Name == name {
				writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"timeperiod": tp})
				return
			}
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusNotFound, 2, "Not Found", "timeperiod not found", nil)

	default:
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "unsupported query parameter: "+query)
	}
}

func (s *Server) handleArchiveJSONCGI(w http.ResponseWriter, r *http.Request) {
	const cgi = "archivejson.cgi"
	q := r.URL.Query()
	query := strings.ToLower(strings.TrimSpace(q.Get("query")))
	if query == "" {
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "missing required query parameter")
		return
	}
	if s.historyStore == nil || s.stateStore == nil || s.opStore == nil {
		writeNagiosJSON(w, r, cgi, query, http.StatusServiceUnavailable, 3, "Service Unavailable", "store not initialized", nil)
		return
	}
	from, to, err := parseReportRange(r)
	if err != nil {
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, err.Error())
		return
	}
	scope, ok := s.requireContactScope(w, r)
	if !ok {
		return
	}
	role := currentRole(r)
	hostName := strings.TrimSpace(q.Get("hostname"))
	serviceDesc := strings.TrimSpace(q.Get("servicedescription"))
	limit := 500
	if raw := strings.TrimSpace(q.Get("count")); raw != "" {
		if parsed, pErr := strconv.Atoi(raw); pErr == nil && parsed > 0 && parsed <= maxHistoryLimit {
			limit = parsed
		}
	}

	switch query {
	case "alertlist", "statechangelist", "statehistory", "logentries":
		entries, qErr := s.historyStore.ListStateHistory(r.Context(), store.HistoryFilter{
			HostName:    hostName,
			ServiceDesc: serviceDesc,
			From:        &from,
			To:          &to,
			Limit:       limit,
		})
		if qErr != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query state history", nil)
			return
		}
		if scope != nil {
			filtered := make([]domain.StateHistoryEntry, 0, len(entries))
			for _, e := range entries {
				if scope.allowsTarget(e.ObjectType, e.HostName, e.ServiceDesc) {
					filtered = append(filtered, e)
				}
			}
			entries = filtered
		}
		entries = redactStateHistoryForRole(entries, role)
		if query == "alertlist" {
			alerts := make([]domain.StateHistoryEntry, 0, len(entries))
			for _, e := range entries {
				st := strings.ToUpper(e.State)
				if st != "OK" && st != "UP" && st != "PENDING" {
					alerts = append(alerts, e)
				}
			}
			writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"alertlist": alerts})
			return
		}
		key := "statechangelist"
		if query == "statehistory" {
			key = "statehistory"
		} else if query == "logentries" {
			key = "logentries"
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{key: nonNilSlice(entries)})

	case "notificationlist":
		notifs, qErr := s.historyStore.ListNotifications(r.Context(), store.HistoryFilter{
			HostName:    hostName,
			ServiceDesc: serviceDesc,
			From:        &from,
			To:          &to,
			Limit:       limit,
		})
		if qErr != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to query notifications", nil)
			return
		}
		if scope != nil {
			filtered := make([]store.NotificationLogEntry, 0, len(notifs))
			for _, n := range notifs {
				if scope.allowsTarget(n.ObjectType, n.HostName, n.ServiceDesc) {
					filtered = append(filtered, n)
				}
			}
			notifs = filtered
		}
		notifs = redactNotificationsForRole(notifs, role)
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"notificationlist": nonNilSlice(notifs)})

	case "availability":
		includeSoft := strings.EqualFold(q.Get("includesoftstates"), "true") || q.Get("includesoftstates") == "1"
		report, rErr := s.computeAvailabilityReport(r.Context(), from, to, hostName, serviceDesc, includeSoft, scope)
		if rErr != nil {
			writeNagiosJSON(w, r, cgi, query, http.StatusInternalServerError, 3, "Error", "failed to compute availability", nil)
			return
		}
		writeNagiosJSON(w, r, cgi, query, http.StatusOK, 0, "Success", "", map[string]any{"availability": report})

	default:
		nagiosCGIError(w, r, cgi, query, http.StatusBadRequest, "unsupported query parameter: "+query)
	}
}
