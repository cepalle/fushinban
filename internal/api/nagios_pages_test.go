// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"html"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func getPage(t *testing.T, srv *Server, token, request string) *httptest.ResponseRecorder {
	t.Helper()
	return doAuthedJSON(t, srv, http.MethodGet, "/nagios/cgi-bin/"+request, token, nil)
}

// postForm sends a form as a tool does, with a user name and a password.
func postForm(t *testing.T, srv *Server, user, password, cgi string, form url.Values, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/nagios/cgi-bin/"+cgi, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func addUser(t *testing.T, st store.AuthStore, name, role, contact string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-"+name), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(t.Context(), store.User{Username: name, Role: role, ContactName: contact, PasswordHash: string(hash)}); err != nil {
		t.Fatal(err)
	}
}

func nagiosPagesNow() time.Time {
	now := time.Now()
	if now.Hour() < 1 || now.UTC().Hour() < 1 {
		now = now.Add(2 * time.Hour)
	}
	return now
}

// The pages that hold what each of them is for, and nothing that a contact may not see.
func TestNagiosPages(t *testing.T) {
	srv, tokens := cgiServerAt(t, nagiosPagesNow())
	for request, wants := range map[string][]string{
		"tac.cgi":    {"Tactical Status Overview", "Network Health"},
		"status.cgi": {"Service Status Details For All Hosts", "crit-a", "statusCRITICAL"},
		"status.cgi?hostgroup=all&style=hostdetail":                     {"Host Status Details For All Host Groups", "down-a"},
		"status.cgi?hostgroup=all&style=overview":                       {"Web Tier"},
		"status.cgi?hostgroup=all&style=summary":                        {"Web Tier", " DOWN"},
		"status.cgi?hostgroup=web&style=grid":                           {"Web Tier", "HTTP"},
		"status.cgi?host=host-a&servicestatustypes=16":                  {"crit-a"},
		"status.cgi?navbarsearch=1&host=host-a":                         {"host-a"},
		"extinfo.cgi?type=0":                                            {""},
		"extinfo.cgi?type=1&host=host-a":                                {"Host Information", "down-a", "Host Commands"},
		"extinfo.cgi?type=2&host=host-a&service=HTTP":                   {"Service Information", "crit-a", "note-a"},
		"extinfo.cgi?type=3":                                            {"note-a"},
		"extinfo.cgi?type=5&hostgroup=web":                              {"Hostgroup Information"},
		"extinfo.cgi?type=6":                                            {"maint-a"},
		"extinfo.cgi?type=7":                                            {"Check Scheduling Queue"},
		"outages.cgi":                                                   {"Network Outages"},
		"config.cgi":                                                    {""},
		"history.cgi?host=all":                                          {"SERVICE ALERT: host-a;HTTP;CRITICAL;HARD"},
		"notifications.cgi?contact=all":                                 {"alice", "notify-by-email"},
		"summary.cgi":                                                   {"Standard Reports", "displaytype"},
		"summary.cgi?report=1&displaytype=1":                            {"Most Recent Alerts", "Displaying all"},
		"summary.cgi?report=1&displaytype=2":                            {"Overall Totals"},
		"summary.cgi?report=1&displaytype=3":                            {"Top Alert Producers", "#1"},
		"summary.cgi?report=1&displaytype=4":                            {"Totals By Hostgroup", "Web Tier"},
		"summary.cgi?report=1&displaytype=5":                            {"Totals By Host", "host-a"},
		"summary.cgi?report=1&displaytype=6":                            {"Totals By Service", "HTTP"},
		"summary.cgi?report=1&displaytype=7":                            {"Totals By Servicegroup"},
		"summary.cgi?report=1&standardreport=5":                         {"Displaying all 1 matching alert producers"},
		"avail.cgi":                                                     {"Step 1"},
		"avail.cgi?report_type=services":                                {"Step 2", "HTTP"},
		"avail.cgi?host=host-a&show_log_entries&timeperiod=last24hours": {"Host 'host-a'"},
		"avail.cgi?host=host-a&service=HTTP&timeperiod=last24hours":     {"Service 'HTTP' On Host 'host-a'", "CRITICAL"},
		"avail.cgi?host=all&timeperiod=last7days":                       {"host-a"},
		"avail.cgi?hostgroup=all&timeperiod=last7days":                  {"web"},
		"trends.cgi":                                                    {"Step 1"},
		"trends.cgi?input=gethost":                                      {"Step 2", "host-a"},
		"trends.cgi?input=getservice":                                   {"Step 3"},
		"trends.cgi?input=getservice&host=host-a":                       {"HTTP"},
		"trends.cgi?host=host-a&service=HTTP&timeperiod=last24hours":    {"createimage", "CRITICAL"},
		"histogram.cgi":                                                 {"Step 1"},
		"histogram.cgi?host=host-a&service=HTTP&timeperiod=last24hours": {"createimage", "breakdown"},
		"statusmap.cgi?host=all":                                        {"host-a", "Layout Method", "Name: host-a"},
		"statusmap.cgi?host=all&layout=0":                               {"2d_coords"},
		"statuswml.cgi":                                                 {"<wml>", "Quick Stats"},
		"statuswml.cgi?style=quickstats":                                {"<?xml", " DOWN"},
		"statuswml.cgi?style=aprobs":                                    {"host-a/HTTP"},
		"statuswml.cgi?style=uprobs":                                    {"Unhandled Problems"},
		"statuswml.cgi?hostgroup=all&style=summary":                     {"Web Tier", "DWN"},
		"statuswml.cgi?hostgroup=all&style=overview":                    {"DWN"},
		"statuswml.cgi?host=host-a":                                     {"Host 'host-a'", "down-a"},
		"statuswml.cgi?host=host-a&service=HTTP":                        {"Service 'HTTP' on host 'host-a'", "Problem acknowledged"},
		"statuswml.cgi?host=host-a&style=servicedetail":                 {"CRI"},
		"statuswrl.cgi?host=all":                                        {"#VRML V2.0 utf8", `"host-a"`},
		"cmd.cgi?cmd_typ=33&host=host-a":                                {"acknowledge host problem", "sticky_ack"},
	} {
		for _, user := range []string{"admin", "alice_op", "alice_viewer"} {
			rec := getPage(t, srv, tokens[user], request)
			body := html.UnescapeString(rec.Body.String())
			if rec.Code != http.StatusOK {
				t.Errorf("%s for %s: %d %.300s", request, user, rec.Code, body)
				continue
			}
			for _, want := range wants {
				if !strings.Contains(body, want) {
					t.Errorf("%s for %s: %q is missing from %s", request, user, want, plain(body[max(strings.Index(body, "</table>"), 0):]))
				}
			}
			for _, hidden := range []string{"down-b", "crit-b", "maint-b", "note-b", "bob"} {
				if user != "admin" && strings.Contains(body, hidden) {
					t.Errorf("%s shows %q to %s", request, hidden, user)
				}
			}
		}
	}
}

var tags = regexp.MustCompile(`<[^>]*>|\s+`)

func plain(page string) string {
	content := tags.ReplaceAllString(page, " ")
	return content[:min(len(content), 1500)]
}

func TestNagiosImages(t *testing.T) {
	srv, tokens := cgiServerAt(t, nagiosPagesNow())
	for _, request := range []string{
		"trends.cgi?createimage&host=host-a&timeperiod=last24hours", "trends.cgi?createimage&smallimage&host=host-a&timeperiod=last24hours",
		"trends.cgi?createimage&host=host-a&service=HTTP&timeperiod=last24hours",
		"histogram.cgi?createimage&host=host-a&service=HTTP&timeperiod=last24hours", "histogram.cgi?createimage&host=host-a&breakdown=monthly&graphstatetypes=3",
		"statusmap.cgi?createimage&host=all&layout=0", "statusmap.cgi?createimage&host=all&layout=1", "statusmap.cgi?createimage&host=all&layout=2",
		"statusmap.cgi?createimage&host=all&layout=3", "statusmap.cgi?createimage&host=all&layout=4", "statusmap.cgi?createimage&host=all&layout=5",
		"statusmap.cgi?createimage&host=all&layout=6", "statusmap.cgi?createimage&host=host-a&layout=5&scaling_factor=0.4",
	} {
		rec := getPage(t, srv, tokens["alice_viewer"], request)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d %s", request, rec.Code, rec.Header().Get("Content-Type"))
			continue
		}
		if dir := os.Getenv("SHINKEN_TEST_IMAGES"); dir != "" { // to look at them
			name := strings.NewReplacer("?", "_", "&", "_", "=", "-").Replace(request)
			if err := os.WriteFile(filepath.Join(dir, name+".png"), rec.Body.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := png.Decode(rec.Body); err != nil {
			t.Errorf("%s: %v", request, err)
		}
	}
}

func TestNagiosBasicAuth(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	addUser(t, st, "carol", "operator", "alice")
	get := func(user, password string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/cgi-bin/status.cgi?host=all", http.NoBody)
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	for name, credentials := range map[string][2]string{"none": {}, "wrong": {"carol", "secret"}, "unknown": {"dave", "secret-dave"}} {
		if rec := get(credentials[0], credentials[1]); rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
			t.Errorf("%s: %d %q, want to be asked for a password", name, rec.Code, rec.Header().Get("WWW-Authenticate"))
		}
	}
	for range 2 { // verified, then remembered
		if rec := get("carol", "secret-carol"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "crit-a") || strings.Contains(rec.Body.String(), "crit-b") {
			t.Fatalf("carol: %d %.300s", rec.Code, rec.Body)
		}
	}
	// What is remembered does not outlive the account.
	u, err := st.GetUserByUsername(t.Context(), "carol")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.authStore.(TokenVersionBumper).BumpUserTokenVersion(t.Context(), u.ID); err != nil {
		t.Fatal(err)
	}
	if rec := get("carol", "secret-carol"); rec.Code != http.StatusUnauthorized {
		t.Errorf("after a logout everywhere: %d, want 401", rec.Code)
	}
	for range loginBackoffThreshold {
		get("carol", "guess")
	}
	if rec := get("carol", "guess"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("guesses are not slowed down: %d", rec.Code)
	}
	// The API itself takes sessions only.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/hosts", http.NoBody)
	req.SetBasicAuth("carol", "secret-carol")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("the API takes a password: %d", rec.Code)
	}
	if rec := getPage(t, srv, tokens["admin"], "status.cgi"); rec.Code != http.StatusOK {
		t.Errorf("a session: %d", rec.Code)
	}
}

func TestNagiosCommandPage(t *testing.T) {
	srv, st, br, _ := setupContactScopeTestServer(t)
	addUser(t, st, "op", "operator", "alice")
	addUser(t, st, "root", "admin", "")
	addUser(t, st, "reader", "viewer", "alice")
	form := func(pairs ...string) url.Values {
		v := url.Values{"cmd_mod": {"2"}}
		for i := 0; i < len(pairs); i += 2 {
			v.Set(pairs[i], pairs[i+1])
		}
		return v
	}
	ack := form("cmd_typ", "33", "host", "host-a", "com_author", "somebody else", "com_data", "on it", "sticky_ack", "on", "send_notification", "on")
	const sent = "successfully submitted"

	rec := postForm(t, srv, "op", "secret-op", "cmd.cgi", ack)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), sent) || len(br.cmds) != 1 {
		t.Fatalf("acknowledge: %d, %d commands, %s", rec.Code, len(br.cmds), plain(rec.Body.String()))
	}
	if c := br.cmds[0]; c.Kind != domain.CmdAcknowledge || c.HostName != "host-a" || c.Author != "op" || c.Comment != "on it" || !c.Sticky || !c.Notify {
		t.Errorf("command = %+v", c)
	}
	for name, try := range map[string]struct {
		status int
		user   string
		form   url.Values
		header []string
	}{
		"a viewer":                  {http.StatusForbidden, "reader", ack, nil},
		"out of reach":              {http.StatusForbidden, "op", form("cmd_typ", "33", "host", "host-b", "com_data", "x"), nil},
		"the whole program":         {http.StatusForbidden, "op", form("cmd_typ", "11"), nil},
		"another site":              {http.StatusForbidden, "op", ack, []string{"Origin", "https://evil.example"}},
		"another site, by its kind": {http.StatusForbidden, "op", ack, []string{"Sec-Fetch-Site", "cross-site"}},
		"no comment":                {http.StatusBadRequest, "op", form("cmd_typ", "33", "host", "host-a"), nil},
		"unknown command":           {http.StatusBadRequest, "op", form("cmd_typ", "99999"), nil},
	} {
		rec := postForm(t, srv, try.user, "secret-"+try.user, "cmd.cgi", try.form, try.header...)
		if rec.Code != try.status || strings.Contains(rec.Body.String(), sent) {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, plain(rec.Body.String()), try.status)
		}
	}
	// A link only opens the form.
	req := httptest.NewRequest(http.MethodGet, "/nagios/cgi-bin/cmd.cgi?"+ack.Encode(), http.NoBody)
	req.SetBasicAuth("op", "secret-op")
	link := httptest.NewRecorder()
	srv.Handler().ServeHTTP(link, req)
	if link.Code != http.StatusOK || !strings.Contains(link.Body.String(), "<form method='post'") {
		t.Errorf("a link: %d %s", link.Code, plain(link.Body.String()))
	}
	if len(br.cmds) != 1 {
		t.Fatalf("commands sent = %+v", br.cmds[1:])
	}
	if rec := postForm(t, srv, "root", "secret-root", "cmd.cgi", form("cmd_typ", "11"), "Origin", "http://example.com"); rec.Code != http.StatusOK || len(br.cmds) != 2 {
		t.Errorf("the whole program, by an administrator from the page: %d", rec.Code)
	}
}

func TestCGIConfig(t *testing.T) {
	srv, st, br, _ := setupContactScopeTestServer(t)
	addUser(t, st, "reader", "viewer", "alice")
	addUser(t, st, "op", "operator", "alice")
	addUser(t, st, "root", "admin", "")
	files := t.TempDir()
	for name, content := range map[string]string{
		"images/logos/router.png": "logo", "stylesheets/status.css": "/* ours */", "ssi/status-header.ssi": "<b>Our network</b>",
		"config.inc.php": "password",
	} {
		file := filepath.Join(files, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "cgi.cfg")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("authorized_for_all_hosts=reader\nauthorized_for_all_services=reader\nauthorized_for_read_only=op\nrefresh_rate=30\nphysical_html_path=" + files + "\n")
	srv.cgiConfig.path = path

	page := func(user, request string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, request, http.NoBody)
		req.SetBasicAuth(user, "secret-"+user)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := page("reader", "/nagios/cgi-bin/status.cgi")
	if body := rec.Body.String(); !strings.Contains(body, "crit-b") || !strings.Contains(body, "<b>Our network</b>") || rec.Header().Get("Refresh") != "30" {
		t.Errorf("status.cgi: %q %s", rec.Header().Get("Refresh"), plain(body))
	}
	if rec := page("op", "/nagios/cgi-bin/status.cgi"); strings.Contains(rec.Body.String(), "crit-b") {
		t.Error("cgi.cfg opened everything to somebody it does not name")
	}
	force := url.Values{"cmd_mod": {"2"}, "cmd_typ": {"96"}, "host": {"host-a"}, "start_time": {"2030-01-01 00:00:00"}}
	if rec := postForm(t, srv, "op", "secret-op", "cmd.cgi", force); rec.Code != http.StatusForbidden || len(br.cmds) != 0 {
		t.Errorf("read_only: %d", rec.Code)
	}
	for name, want := range map[string]string{
		"/nagios/images/logos/router.png": "logo", "/nagios/stylesheets/status.css": "/* ours */", "/nagios/stylesheets/common.css": ".navBar", "/nagios/images/ack.gif": "<svg",
	} {
		if rec := page("op", name); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %.80s", name, rec.Code, rec.Body)
		}
	}
	for _, name := range []string{"/nagios/config.inc.php", "/nagios/images/../config.inc.php", "/nagios/images/%2e%2e/config.inc.php", "/nagios/images/logos", "/nagios/images/none.gif"} {
		if rec := page("op", name); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "password") {
			t.Errorf("%s: %d %.80s", name, rec.Code, rec.Body)
		}
	}

	// It is read again when it changes, and may let a user stop the program.
	write("authorized_for_system_commands=reader\nauthorized_for_system_information=reader\nauthorized_for_all_services=\n")
	if rec := page("reader", "/nagios/cgi-bin/status.cgi"); strings.Contains(rec.Body.String(), "crit-b") {
		t.Error("the rights taken away are still there")
	}
	restart := url.Values{"cmd_mod": {"2"}, "cmd_typ": {"13"}}
	if rec := postForm(t, srv, "reader", "secret-reader", "cmd.cgi", restart); rec.Code != http.StatusOK {
		t.Errorf("a user whom cgi.cfg lets command the program is refused: %d %s", rec.Code, rec.Body)
	}
	// That says nothing about the hosts of others.
	disable := url.Values{"cmd_mod": {"2"}, "cmd_typ": {"48"}, "host": {"host-b"}}
	if rec := postForm(t, srv, "reader", "secret-reader", "cmd.cgi", disable); rec.Code != http.StatusForbidden {
		t.Errorf("a command about the host of someone else: %d", rec.Code)
	}
}

func TestVisibleStateIsACopy(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)
	for _, user := range []string{"alice_viewer", "admin", "alice_viewer", "op_global"} {
		rec := getPage(t, srv, tokens[user], "status.cgi?host=all")
		if seesAll := strings.Contains(rec.Body.String(), "crit-b"); seesAll != (user == "admin" || user == "op_global") {
			t.Errorf("%s sees everything: %v", user, seesAll)
		}
	}
}

func TestNagiosCommandErrorStatusAndCacheInvalidation(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	addUser(t, st, "root", "admin", "")

	// 1. Prime the 5s CGI cache with status.cgi, then mutate the store and send a command via
	// cmd.cgi: the very next status.cgi must see the updated output immediately without waiting 5s.
	before := getPage(t, srv, tokens["admin"], "status.cgi?host=all")
	if before.Code != http.StatusOK || strings.Contains(before.Body.String(), "UPDATED-AFTER-CMD") {
		t.Fatalf("priming status.cgi failed: %d", before.Code)
	}
	if err := st.UpsertHostStatus(context.Background(), domain.HostStatus{
		Name:   "host-a",
		State:  domain.HostUp,
		Output: "UPDATED-AFTER-CMD",
	}); err != nil {
		t.Fatalf("UpsertHostStatus: %v", err)
	}
	form := url.Values{"cmd_mod": {"2"}, "cmd_typ": {"1"}, "host": {"host-a"}, "com_data": {"hello"}}
	if rec := postForm(t, srv, "root", "secret-root", "cmd.cgi", form); rec.Code != http.StatusOK {
		t.Fatalf("cmd.cgi POST failed: %d %s", rec.Code, plain(rec.Body.String()))
	}
	after := getPage(t, srv, tokens["admin"], "status.cgi?host=all&style=hostdetail")
	if after.Code != http.StatusOK || !strings.Contains(after.Body.String(), "UPDATED-AFTER-CMD") {
		t.Errorf("cgiState cache was not invalidated after cmd.cgi POST: %d %s", after.Code, plain(after.Body.String()))
	}

	// 2. Client/business errors returned by Scheduler RPC must map to 4xx (not 502 Bad Gateway).
	for name, tc := range map[string]struct {
		err        error
		wantStatus int
		wantDetail string
	}{
		"rpc 404 unknown comment": {
			err:        &rpc.HTTPError{StatusCode: http.StatusNotFound, Body: `{"error":"not found: unknown comment \"999\""}`},
			wantStatus: http.StatusNotFound,
			wantDetail: "unknown comment",
		},
		"rpc 400 validation": {
			err:        &rpc.HTTPError{StatusCode: http.StatusBadRequest, Body: `{"detail":"invalid target"}`},
			wantStatus: http.StatusBadRequest,
			wantDetail: "invalid target",
		},
		"rpc 409 conflict": {
			err:        &rpc.HTTPError{StatusCode: http.StatusConflict, Body: `{"error":"stale epoch"}`},
			wantStatus: http.StatusConflict,
			wantDetail: "stale epoch",
		},
		"upstream 500 stays 502": {
			err:        &rpc.HTTPError{StatusCode: http.StatusInternalServerError, Body: `{"error":"boom"}`},
			wantStatus: http.StatusBadGateway,
		},
		"network error stays 502": {
			err:        errors.New("dial tcp: connection refused"),
			wantStatus: http.StatusBadGateway,
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv.commands = errCommandBroker{err: tc.err}
			rec := postForm(t, srv, "root", "secret-root", "cmd.cgi", url.Values{
				"cmd_mod": {"2"}, "cmd_typ": {"2"}, "com_id": {"999"},
			})
			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, plain(rec.Body.String()))
			}
			if tc.wantDetail != "" && !strings.Contains(rec.Body.String(), tc.wantDetail) {
				t.Errorf("body does not mention %q: %s", tc.wantDetail, plain(rec.Body.String()))
			}
		})
	}
}
