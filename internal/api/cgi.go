// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
	"github.com/cepalle/shinken-go/internal/nagjson"
	"github.com/cepalle/shinken-go/internal/store"
)

// nagiosCGI is one of the JSON CGIs of Nagios Core 4.
type nagiosCGI struct {
	name    string
	queries map[string]cgiQuery
}

// cgiQuery is one of the queries a CGI answers, with the options it takes besides those that
// all of them do. Any other option is refused: ignoring a filter would answer something else than
// what was asked.
type cgiQuery struct {
	options []string
	answer  func(*Server, *cgiRequest) (nagjson.Object, error)
}

type cgiRequest struct {
	*http.Request

	values  url.Values
	format  nagjson.Format
	page    nagjson.Page
	details bool
	scope   *catalog.Scope
	role    string
	at      time.Time
}

// get returns an option, or "" when it is not given.
func (r *cgiRequest) get(option string) string { return strings.TrimSpace(r.values.Get(option)) }

// need returns options that the query cannot do without.
func (r *cgiRequest) need(option string) (string, error) {
	if v := r.get(option); v != "" {
		return v, nil
	}
	return "", &cgiError{http.StatusBadRequest, cgiOptionMissing, option + " must be specified"}
}

type cgiResult int

// The outcomes that the CGIs of Nagios tell apart.
const (
	cgiSuccess       cgiResult = 0
	cgiReadError     cgiResult = 2
	cgiOptionInvalid cgiResult = 3
	cgiOptionMissing cgiResult = 4
	cgiValueInvalid  cgiResult = 6
)

func (c cgiResult) String() string {
	switch c {
	case cgiSuccess:
		return "Success"
	case cgiOptionInvalid:
		return "Option Invalid"
	case cgiOptionMissing:
		return "Option Missing"
	case cgiValueInvalid:
		return "Option Value Invalid"
	case cgiReadError:
	}
	return "Unable to Read Data"
}

type cgiError struct {
	status  int
	result  cgiResult
	message string
}

func (e *cgiError) Error() string { return e.message }

func cgiInvalidValue(option, value string) error {
	return &cgiError{http.StatusBadRequest, cgiValueInvalid, fmt.Sprintf("the %s option value '%s' is invalid", option, value)}
}

var (
	errCGINotFound = &cgiError{http.StatusNotFound, cgiValueInvalid, "there is no such object"}
	errCGIScope    = &cgiError{http.StatusForbidden, cgiValueInvalid, errOutOfScope.Error()}
	errCGINoStore  = &cgiError{http.StatusServiceUnavailable, cgiReadError, "store is not initialized"}
)

// cgiCommonOptions are taken by every query. dateformat and NagFormId only matter to the web
// pages of Nagios.
var cgiCommonOptions = []string{"query", "formatoptions", "start", "count", "details", "dateformat", "NagFormId"}

func (s *Server) handleNagiosCGI(cgi *nagiosCGI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values, err := nagiosOptions(w, r)
		if err != nil {
			writeProblemReq(w, r, http.StatusBadRequest, "invalid_form", "the form could not be read")
			return
		}
		req := &cgiRequest{
			Request: r, values: url.Values(values), scope: scopeOf(r), role: currentRole(r), at: time.Now().UTC(),
		}
		data, err := cgi.answer(s, req)
		outcome := &cgiError{status: http.StatusOK}
		if err != nil && !errors.As(err, &outcome) {
			s.logger.Warn("nagios CGI failed", "request_id", RequestIDFromContext(r.Context()), "cgi", cgi.name, "err", err)
			outcome = &cgiError{http.StatusInternalServerError, cgiReadError, "the data could not be read"}
		}
		if data == nil {
			data = nagjson.Object{}
		}
		started, _ := s.programIdentity(r.Context())
		user := ""
		if claims := currentClaims(r); claims != nil {
			user = claims.Username
		}
		writeJSON(w, outcome.status, nagjson.Object{
			"format_version": 0,
			"result": nagjson.Object{
				"query_time":       nagjson.Time(&req.at),
				"cgi":              cgi.name,
				"user":             user,
				"query":            req.get("query"),
				"query_status":     "released",
				"program_start":    nagjson.Time(&started),
				"last_data_update": nagjson.Time(&req.at), // read when asked
				"type_code":        int(outcome.result),
				"type_text":        outcome.result.String(),
				"message":          outcome.message,
			},
			"data": data,
		})
	}
}

func (c *nagiosCGI) answer(s *Server, r *cgiRequest) (nagjson.Object, error) {
	name, err := r.need("query")
	if err != nil {
		return nil, err
	}
	if name == "help" {
		return c.help(), nil
	}
	query, known := c.queries[name]
	if !known {
		return nil, cgiInvalidValue("query", name)
	}
	if err := r.parse(name, query.options); err != nil {
		return nil, err
	}
	data, err := query.answer(s, r)
	if err != nil {
		return nil, err
	}
	data["selectors"] = r.selectors(query.options)
	return data, nil
}

// help lists the queries, and the options each of them takes.
func (c *nagiosCGI) help() nagjson.Object {
	queries := make(nagjson.Object, len(c.queries))
	for name, query := range c.queries {
		queries[name] = nagjson.Object{"options": append(slices.Clone(cgiCommonOptions), query.options...)}
	}
	return nagjson.Object{"queries": queries}
}

func (r *cgiRequest) parse(query string, options []string) error {
	for _, option := range slices.Sorted(maps.Keys(r.values)) {
		if option != "" && !slices.Contains(cgiCommonOptions, option) && !slices.Contains(options, option) {
			return &cgiError{http.StatusBadRequest, cgiOptionInvalid, fmt.Sprintf("the option '%s' is not supported by the query '%s'", option, query)}
		}
	}
	var err error
	if r.format, err = nagjson.ParseFormat(r.get("formatoptions")); err != nil {
		return &cgiError{http.StatusBadRequest, cgiValueInvalid, err.Error()}
	}
	switch raw := r.get("details"); raw {
	case "", "false", "0":
	case "true", "1":
		r.details = true
	default:
		return cgiInvalidValue("details", raw)
	}
	for option, value := range map[string]*int{"start": &r.page.Start, "count": &r.page.Count} {
		raw := r.get(option)
		if raw == "" {
			continue
		}
		if *value, err = strconv.Atoi(raw); err != nil || *value < 0 {
			return cgiInvalidValue(option, raw)
		}
	}
	return nil
}

// selectors repeats what the answer is limited to.
func (r *cgiRequest) selectors(options []string) nagjson.Object {
	out := nagjson.Object{}
	if r.page.Start > 0 {
		out["start"] = r.page.Start
	}
	if r.page.Count > 0 {
		out["count"] = r.page.Count
	}
	for _, option := range options {
		if v := r.get(option); v != "" {
			out[option] = v
		}
	}
	return out
}

// choices reads an option that lists names, and returns the values they stand for: nil when the
// option is not given.
func cgiChoices[T any](r *cgiRequest, option string, values map[string]T) ([]T, error) {
	var out []T
	for name := range strings.FieldsSeq(r.get(option)) {
		v, known := values[name]
		if !known {
			return nil, cgiInvalidValue(option, name)
		}
		out = append(out, v)
	}
	return out, nil
}

// notFound tells a missing object from a failure to read it.
func cgiNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return errCGINotFound
	}
	return err
}
