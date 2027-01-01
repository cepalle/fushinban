// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/clock"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

type infraCase struct {
	args string
	code int
	want string // in the output
}

func runInfraCases(t *testing.T, r *HybridRunner, prefix string, cases []infraCase) {
	t.Helper()
	for _, c := range cases {
		res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: prefix + " " + c.args})
		if res.ExitCode != c.code || !strings.Contains(res.Output, c.want) {
			t.Errorf("%s: got %d %q, want %d with %q", c.args, res.ExitCode, res.Output, c.code, c.want)
		}
	}
}

func hostPort(t *testing.T, rawURL string) (host, port string) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname(), u.Port()
}

func TestCheckMySQL_Arguments(t *testing.T) {
	runInfraCases(t, NewHybridRunner(), "builtin://check_mysql", []infraCase{
		{"", 3, "requires -H"},
		{"-H db --sslmode maybe", 3, "--sslmode"},
		{"-H 127.0.0.1 --sslmode disable", 2, "blocked"},
	})
}

// TestCheckMySQL_Live runs against the servers of the integration tests.
func TestCheckMySQL_Live(t *testing.T) {
	for _, variable := range []string{"FUSHINBAN_TEST_MYSQL_URL", "FUSHINBAN_TEST_MARIADB_URL"} {
		t.Run(variable, func(t *testing.T) {
			raw := os.Getenv(variable)
			if raw == "" {
				t.Skip(variable + " not set")
			}
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			password, _ := u.User.Password()
			prefix := fmt.Sprintf("builtin://check_mysql -H %s -p %s -U %s", u.Hostname(), u.Port(), u.User.Username())
			runInfraCases(t, loopbackRunner(), prefix, []infraCase{
				{"--password wrong", 2, "Access denied"},
			})
			runInfraCases(t, loopbackRunner(), prefix+" --password "+password, []infraCase{
				{"--mode ping", 0, "answers in"},
				{"--mode connections", 0, "connections ("},
				{"--mode connections -w 0:0 -c 100", 1, "threshold 0:0"},
				{"--mode replication-lag", 0, "not a replica"},
				{"--mode database-size", 3, "requires -d"},
				{"--mode database-size -d mysql", 0, "mysql size"},
				{"--mode tx-age", 0, "oldest transaction"},
				{"--mode status --metric Threads_connected -c 0:0", 2, "Threads_connected="},
				{"--mode status --metric Nothing_like_it", 3, "does not exist"},
				{"--mode status --metric Threads_connected --expect 99999", 2, "expected"},
				{"--mode other", 3, "unsupported mode"},
			})
		})
	}
}

var soapMethod = regexp.MustCompile(`<soapenv:Body><(\w+)`)

// fakeVSphere answers with what a vCenter sends for each request.
type fakeVSphere struct {
	logins  atomic.Int32
	session atomic.Value
	objects map[string]string // by the type asked for
}

func (f *fakeVSphere) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	body := string(raw)
	method := soapMethod.FindStringSubmatch(body)[1]
	answer := func(content string) {
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsd="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body>%s</soapenv:Body></soapenv:Envelope>`, content)
	}
	fault := func(kind, text string) {
		w.WriteHeader(http.StatusInternalServerError)
		answer(fmt.Sprintf(`<soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>%s</faultstring><detail><%sFault xmlns="urn:vim25" xsi:type="%s"></%sFault></detail></soapenv:Fault>`, text, kind, kind, kind))
	}
	reply := func(content string) {
		answer("<" + method + `Response xmlns="urn:vim25">` + content + "</" + method + "Response>")
	}
	switch method {
	case "RetrieveServiceContent":
		reply(`<returnval><rootFolder type="Folder">group-d1</rootFolder><propertyCollector type="PropertyCollector">propertyCollector</propertyCollector><viewManager type="ViewManager">ViewManager</viewManager><about><fullName>VMware vCenter Server 8.0.3</fullName></about><sessionManager type="SessionManager">SessionManager</sessionManager></returnval>`)
		return
	case "Login":
		if !strings.Contains(body, "<password>p&lt;w</password>") {
			fault("InvalidLogin", "Cannot complete login due to an incorrect user name or password.")
			return
		}
		session := fmt.Sprintf("session-%d", f.logins.Add(1))
		f.session.Store(session)
		http.SetCookie(w, &http.Cookie{Name: "vmware_soap_session", Value: session, Path: "/"})
		reply(`<returnval><key>k</key></returnval>`)
		return
	}
	cookie, err := r.Cookie("vmware_soap_session")
	if err != nil || cookie.Value != f.session.Load() {
		fault("NotAuthenticated", "The session is not authenticated.")
		return
	}
	switch method {
	case "CreateContainerView":
		reply(`<returnval type="ContainerView">view-1</returnval>`)
	case "DestroyView":
		reply("")
	case "RetrievePropertiesEx":
		kind, _, _ := strings.Cut(strings.SplitN(body, "<propSet><type>", 2)[1], "</type>")
		content, ok := f.objects[kind]
		if !ok {
			fault("NoPermission", "Permission to perform this operation was denied.")
			return
		}
		first, rest, more := strings.Cut(content, "<!--next page-->")
		token := ""
		if more {
			token = "<token>1</token>"
			f.objects["next"] = rest
		}
		reply("<returnval>" + token + first + "</returnval>")
	case "ContinueRetrievePropertiesEx":
		reply("<returnval>" + f.objects["next"] + "</returnval>")
	default:
		fault("NotSupported", method)
	}
}

func vsphereObject(kind, id string, properties ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<objects><obj type="%s">%s</obj>`, kind, id)
	for i := 0; i < len(properties); i += 2 {
		fmt.Fprintf(&b, `<propSet><name>%s</name><val xsi:type="xsd:string">%s</val></propSet>`, properties[i], properties[i+1])
	}
	b.WriteString("</objects>")
	return b.String()
}

func TestCheckVMware(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	alarm := func(entityKind, entity, id, color string, acknowledged bool) string {
		return fmt.Sprintf(`<AlarmState><key>%s</key><entity type="%s">%s</entity><alarm type="Alarm">%s</alarm><overallStatus>%s</overallStatus><acknowledged>%t</acknowledged></AlarmState>`, id, entityKind, entity, id, color, acknowledged)
	}
	host := func(id, name, state, maintenance, color, cpu string) string {
		return vsphereObject("HostSystem", id, "name", name, "runtime.connectionState", state, "runtime.inMaintenanceMode", maintenance, "summary.overallStatus", color,
			"summary.quickStats.overallCpuUsage", cpu, "summary.hardware.cpuMhz", "2000", "summary.hardware.numCpuCores", "10",
			"summary.quickStats.overallMemoryUsage", "32768", "summary.hardware.memorySize", "68719476736")
	}
	fake := &fakeVSphere{objects: map[string]string{
		"HostSystem": host("host-1", "esx1.lan", "connected", "false", "green", "5000") + "<!--next page-->" + host("host-2", "esx2.lan", "disconnected", "false", "gray", "19900") +
			host("host-3", "esx3.lan", "connected", "true", "green", "19000") + host("host-4", "esx4.lan", "connected", "false", "yellow", "100"),
		"Datastore": vsphereObject("Datastore", "ds-1", "name", "SAN 1", "summary.accessible", "true", "summary.capacity", "107374182400", "summary.freeSpace", "5368709120") +
			vsphereObject("Datastore", "ds-2", "name", "NFS", "summary.accessible", "false"),
		"VirtualMachine": vsphereObject("VirtualMachine", "vm-1", "name", "web", "runtime.powerState", "poweredOn", "runtime.connectionState", "connected", "guestHeartbeatStatus", "red", "config.template", "false",
			"snapshot", `<currentSnapshot type="VirtualMachineSnapshot">s2</currentSnapshot><rootSnapshotList><snapshot type="VirtualMachineSnapshot">s1</snapshot><name>before &amp; after</name><createTime>2026-12-26T12:00:00Z</createTime><childSnapshotList><name>newer</name><createTime>2026-12-31T00:00:00.123+01:00</createTime></childSnapshotList></rootSnapshotList>`) +
			vsphereObject("VirtualMachine", "vm-2", "name", "old", "runtime.powerState", "poweredOff", "runtime.connectionState", "connected", "config.template", "false") +
			vsphereObject("VirtualMachine", "vm-3", "name", "model", "runtime.powerState", "poweredOff", "config.template", "true"),
		"Folder": `<objects><obj type="Folder">group-d1</obj><propSet><name>triggeredAlarmState</name><val xsi:type="ArrayOfAlarmState">` +
			alarm("HostSystem", "host-1", "alarm-1", "yellow", false) + alarm("VirtualMachine", "vm-1", "alarm-2", "red", false) + alarm("VirtualMachine", "vm-2", "alarm-3", "red", true) + `</val></propSet></objects>`,
		"ManagedEntity": vsphereObject("HostSystem", "host-1", "name", "esx1.lan") + vsphereObject("VirtualMachine", "vm-1", "name", "web"),
		"Alarm":         vsphereObject("Alarm", "alarm-1", "info.name", "Host memory usage") + vsphereObject("Alarm", "alarm-2", "info.name", "Virtual machine CPU usage"),
	}}
	srv := httptest.NewTLSServer(fake)
	defer srv.Close()
	r := NewHybridRunner(WithNetPolicy(netguard.Policy{AllowLoopback: true}), WithClock(clock.NewFake(now)))
	hostname, port := hostPort(t, srv.URL)
	server := fmt.Sprintf("builtin://check_vmware -H %s -p %s -U mon", hostname, port)
	prefix := server + " --password p<w -k"

	runInfraCases(t, r, server+" --password p<w", []infraCase{{"--mode host", 2, "certificate"}})
	runInfraCases(t, r, server+" -k --password bad", []infraCase{{"--mode host", 2, "mon cannot sign in: Cannot complete login"}})
	runInfraCases(t, r, prefix, []infraCase{
		{"--mode host", 2, "esx2.lan is disconnected, esx3.lan is in maintenance mode, esx4.lan is connected, status yellow"},
		{"--mode host --name esx1.lan", 0, "esx1.lan is connected, status green"},
		{"--mode host --name esx9*", 2, "nothing is named"},
		{"--mode cpu", 2, "esx3.lan uses 95.0% of its cpu (19000/20000 MHz) (threshold 90), esx2.lan is disconnected: no measurement"},
		{"--mode memory --name esx1.lan", 0, "50.0% of its memory (32768/65536 MB)"},
		{"--mode datastore", 2, "SAN 1 is 95.0% full (5.0 GB free) (threshold 90), NFS is not accessible"},
		{"--mode vm", 2, "web is on, heartbeat red"},
		{"--mode vm --name old", 2, "old is poweredOff"},
		{"--mode vm --name model", 3, "is a template"},
		{"--mode snapshots", 1, `snapshot "before & after" of web is 5.0 days old (threshold 3)`},
		{"--mode snapshots -w 30 -c 60", 0, "newer"},
		{"--mode alarms", 2, "web: Virtual machine CPU usage, esx1.lan: Host memory usage"},
		{"--mode alarms --name esx1.lan", 1, "esx1.lan: Host memory usage"},
		{"--mode alarms --name other", 0, "no alarm"},
		{"--mode vm -w nonsense --name [", 3, "invalid --name"},
		{"--mode cpu -w nonsense", 3, "-w:"},
		{"--mode other", 3, "unsupported mode"},
	})
	if got := fake.logins.Load(); got != 1 {
		t.Errorf("%d sessions opened for the same user, want 1", got)
	}

	// vCenter restarted, or closed the session: the check signs in again.
	fake.session.Store("gone")
	delete(fake.objects, "Datastore")
	runInfraCases(t, r, prefix, []infraCase{
		{"--mode host --name esx1.lan", 0, "connected"},
		{"--mode datastore", 3, "mon may not read this"},
	})
	if got := fake.logins.Load(); got != 2 {
		t.Errorf("%d sessions opened after a restart, want 2", got)
	}
}

func TestCheckVMware_SingleflightColdLogin(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gate := make(chan struct{})
	var logins atomic.Int32
	fake := &fakeVSphere{objects: map[string]string{
		"HostSystem": vsphereObject("HostSystem", "host-1", "name", "esx1.lan", "runtime.connectionState", "connected", "runtime.inMaintenanceMode", "false", "summary.overallStatus", "green"),
	}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if m := soapMethod.FindStringSubmatch(body); len(m) == 2 && m[1] == "Login" {
			if logins.Add(1) == 1 {
				<-gate
			}
		}
		r.Body = io.NopCloser(strings.NewReader(body))
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()

	r := NewHybridRunner(WithNetPolicy(netguard.Policy{AllowLoopback: true}), WithClock(clock.NewFake(now)))
	hostname, port := hostPort(t, srv.URL)
	cmd := fmt.Sprintf("builtin://check_vmware -H %s -p %s -U mon --password p<w -k --mode host", hostname, port)

	var wg sync.WaitGroup
	errs := make(chan string, 6)
	for range 6 {
		wg.Go(func() {
			res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: cmd})
			if res.ExitCode != 0 {
				errs <- fmt.Sprintf("exit=%d out=%q", res.ExitCode, res.Output)
			}
		})
	}
	// Let goroutines queue on singleflight, then release the single Login call.
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("concurrent check_vmware failed: %s", e)
	}
	if got := logins.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 6 cold logins into 1, got %d", got)
	}
}

// TestCheckVMware_Live runs against vcsim, the simulator of the vSphere API published by VMware.
func TestCheckVMware_Live(t *testing.T) {
	addr := os.Getenv("FUSHINBAN_TEST_VSPHERE_URL")
	if addr == "" {
		t.Skip("FUSHINBAN_TEST_VSPHERE_URL not set")
	}
	u, err := url.Parse(addr)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	runInfraCases(t, loopbackRunner(), fmt.Sprintf("builtin://check_vmware -H %s -p %s -k -U %s --password %s", u.Hostname(), u.Port(), u.User.Username(), password), []infraCase{
		{"--mode host", 0, "is connected"},
		{"--mode cpu", 0, "of its cpu"},
		{"--mode memory", 0, "of its memory"},
		{"--mode datastore", 0, "full"},
		{"--mode vm", 0, "is on"},
		{"--mode snapshots", 0, "no snapshot"},
		{"--mode alarms", 0, "no alarm"},
	})
}

func winrmAnswer(action, body string) string {
	return `<s:Envelope xml:lang="en-US" xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:n="http://schemas.xmlsoap.org/ws/2004/09/enumeration" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd" xmlns:p="http://schemas.microsoft.com/wbem/wsman/1/wsman.xsd" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><s:Header><a:Action>` + action + `</a:Action></s:Header><s:Body>` + body + `</s:Body></s:Envelope>`
}

// fakeWinRM answers with what Windows sends: a query on some properties gives XmlFragment elements.
func fakeWinRM(rows map[string][]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "application/soap+xml;charset=UTF-8")
		if strings.Contains(body, "<n:Pull>") {
			class, _, _ := strings.Cut(strings.SplitN(body, "<n:EnumerationContext>", 2)[1], "</")
			_, _ = io.WriteString(w, winrmAnswer("PullResponse", "<n:PullResponse><n:Items><w:XmlFragment>"+strings.Join(rows[class][1:], "</w:XmlFragment><w:XmlFragment>")+"</w:XmlFragment></n:Items><n:EndOfSequence/></n:PullResponse>"))
			return
		}
		for class, items := range rows {
			// Windows does not understand a query whose quotes are character references.
			if !strings.Contains(body, "FROM "+class) || strings.Contains(body, "&#") {
				continue
			}
			content := ""
			if len(items) > 0 {
				content = "<w:XmlFragment>" + items[0] + "</w:XmlFragment>"
			}
			end := "<n:EnumerationContext>" + class + "</n:EnumerationContext>"
			if len(items) < 2 {
				end = "<n:EnumerationContext></n:EnumerationContext><w:EndOfSequence></w:EndOfSequence>"
			}
			_, _ = io.WriteString(w, winrmAnswer("EnumerateResponse", "<n:EnumerateResponse>"+end+"<w:Items>"+content+"</w:Items></n:EnumerateResponse>"))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, winrmAnswer("fault", `<s:Fault><s:Code><s:Value>s:Sender</s:Value></s:Code><s:Reason><s:Text xml:lang="">The WS-Management service cannot process the request.</s:Text></s:Reason><s:Detail><f:WSManFault xmlns:f="http://schemas.microsoft.com/wbem/wsman/1/wsmanfault" Code="2150858778"><f:Message><f:ProviderFault>The class does not exist.</f:ProviderFault></f:Message></f:WSManFault></s:Detail></s:Fault>`))
	}
}

// ntlmChallenge is the second message of the NTLM exchange.
func ntlmChallenge() string {
	msg := make([]byte, 56)
	copy(msg, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(msg[8:], 2)
	binary.LittleEndian.PutUint32(msg[16:], 56)         // target name offset
	binary.LittleEndian.PutUint32(msg[20:], 0xa2898205) // Unicode, NTLM, target information, 128 and 56 bits
	copy(msg[24:], "\x01\x23\x45\x67\x89\xab\xcd\xef")
	binary.LittleEndian.PutUint16(msg[40:], 4)
	binary.LittleEndian.PutUint16(msg[42:], 4)
	binary.LittleEndian.PutUint32(msg[44:], 56)
	return base64.StdEncoding.EncodeToString(append(msg, 0, 0, 0, 0))
}

func TestCheckWinRM(t *testing.T) {
	property := func(pairs ...string) string {
		var b strings.Builder
		for i := 0; i < len(pairs); i += 2 {
			fmt.Fprintf(&b, `<p:%s xmlns:p="urn:x">%s</p:%s>`, pairs[i], pairs[i+1], pairs[i])
		}
		return b.String()
	}
	service := func(name, state, start, exit string) string {
		return property("Name", name, "State", state, "StartMode", start, "ExitCode", exit)
	}
	windows := fakeWinRM(map[string][]string{
		"Win32_PerfFormattedData_PerfOS_Processor": {property("PercentProcessorTime", "88")},
		"Win32_OperatingSystem": {property("TotalVisibleMemorySize", "8388608", "FreePhysicalMemory", "4194304") +
			`<LastBootUpTime><cim:Datetime xmlns:cim="urn:cim">2026-12-31T10:00:00+01:00</cim:Datetime></LastBootUpTime><LocalDateTime><cim:Datetime xmlns:cim="urn:cim">2026-12-31T10:05:00.5+01:00</cim:Datetime></LocalDateTime>`},
		"Win32_LogicalDisk": {
			property("DeviceID", "C:", "Size", "107374182400", "FreeSpace", "53687091200"),
			property("DeviceID", "D:", "Size", "107374182400", "FreeSpace", "5368709120"),
			property("DeviceID", "E:"),
		},
		"Win32_Service": {
			service("Spooler", "Running", "Auto", "0"),
			service("sppsvc", "Stopped", "Auto", "0"),
			service("MSSQLSERVER", "Stopped", "Auto", "1067"),
			service("W32Time", "Stopped", "Manual", "1077"),
		},
		"Win32_Nothing": {},
	})
	check := func(t *testing.T, handler http.HandlerFunc, auth string, cases []infraCase) {
		srv := httptest.NewTLSServer(handler)
		defer srv.Close()
		host, port := hostPort(t, srv.URL)
		runInfraCases(t, loopbackRunner(), fmt.Sprintf(`builtin://check_winrm -H %s -p %s -k -U 'LAB\mon' --password pw --auth %s`, host, port, auth), cases)
	}

	t.Run("basic", func(t *testing.T) {
		check(t, func(w http.ResponseWriter, r *http.Request) {
			if user, password, _ := r.BasicAuth(); user != `LAB\mon` || password != "pw" {
				w.Header().Set("WWW-Authenticate", "Negotiate")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			windows(w, r)
		}, "basic", []infraCase{
			{"--mode cpu", 1, "processor 88% busy (threshold 85)"},
			{"--mode memory", 0, "memory 50.0% used (4.0 of 8.0 GB)"},
			{"--mode disk", 2, "D: 95.0% full (5.0 GB free) (threshold 90)"},
			{"--mode disk --name c", 0, "C: 50.0% full"},
			{"--mode disk --exclude D:", 0, "C: 50.0% full"},
			{"--mode disk --name Z:", 2, "no such disk"},
			{"--mode services", 2, "service MSSQLSERVER is stopped"},
			{"--mode services --exclude mssql*", 0, "2 services checked"},
			{"--mode services --name spooler,W32Time,Nope", 2, "service W32Time is stopped, service Nope does not exist"},
			{"--mode uptime", 0, "started 5m0s ago"},
			{"--mode uptime -w 600:", 1, "threshold 600:"},
			{"--mode query --query 'SELECT * FROM Win32_Service'", 0, "4 results"},
			{"--mode query --query 'SELECT * FROM Win32_Service' --metric ExitCode -c 1000", 2, "MSSQLSERVER_ExitCode=1067"},
			{"--mode query --query 'SELECT * FROM Win32_Service' --metric State", 3, "is not a number"},
			{"--mode query --query 'SELECT * FROM Win32_Nothing' --metric X", 3, "no result"},
			{"--mode query --query 'SELECT * FROM Win32_Missing'", 2, "The class does not exist."},
			{"--mode query", 3, "requires --query"},
			{"--mode other", 3, "unsupported mode"},
		})
	})

	t.Run("ntlm", func(t *testing.T) {
		check(t, func(w http.ResponseWriter, r *http.Request) {
			token, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "Negotiate "))
			switch {
			case len(token) < 12:
				w.Header().Set("WWW-Authenticate", "Negotiate")
				w.WriteHeader(http.StatusUnauthorized)
			case token[8] == 1:
				w.Header().Set("WWW-Authenticate", "Negotiate "+ntlmChallenge())
				w.WriteHeader(http.StatusUnauthorized)
			case token[8] == 3 && strings.Contains(strings.ReplaceAll(string(token), "\x00", ""), "mon"):
				windows(w, r)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}, "ntlm", []infraCase{
			{"--mode disk", 2, "D: 95.0% full"},
		})
	})

	t.Run("refused", func(t *testing.T) {
		check(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", "Kerberos")
			w.WriteHeader(http.StatusUnauthorized)
		}, "ntlm", []infraCase{{"--mode disk", 2, "is refused (accepted: Kerberos)"}})
	})

	runInfraCases(t, NewHybridRunner(), "builtin://check_winrm", []infraCase{
		{"-U a", 3, "requires -H"},
		{"-H w -U a --auth kerberos", 3, "unsupported --auth"},
		{"-H 127.0.0.1 -U a", 2, "blocked"},
	})
}

// TestCheckWinRM_Live runs against a real Windows, the runner of the continuous integration.
func TestCheckWinRM_Live(t *testing.T) {
	addr := os.Getenv("FUSHINBAN_TEST_WINRM_URL")
	if addr == "" {
		t.Skip("FUSHINBAN_TEST_WINRM_URL not set")
	}
	u, err := url.Parse(addr)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	prefix := fmt.Sprintf("builtin://check_winrm -H %s -p %s -k -U %s", u.Hostname(), u.Port(), u.User.Username())
	runInfraCases(t, loopbackRunner(), prefix+" --password wrong", []infraCase{{"--mode memory", 2, "is refused"}})
	runInfraCases(t, loopbackRunner(), prefix+" --password "+password, []infraCase{
		{"--mode cpu -w 200 -c 200", 0, "busy"},
		{"--mode memory -w 200 -c 200", 0, "used ("},
		{"--mode disk --name C: -w 200 -c 200", 0, "C: "},
		{"--mode services --name WinRM", 0, "1 services checked"},
		{"--mode uptime", 0, "started "},
		{"--mode query --query 'SELECT Name, ProcessId FROM Win32_Service'", 0, " results"},
		{`--mode query --query "SELECT Name FROM Win32_Service WHERE Name='WinRM' AND ProcessId > 0 AND ProcessId < 4000000000"`, 0, "1 results"},
		{"--mode query --query 'SELECT * FROM Win32_NoSuchClass'", 2, "WINDOWS CRITICAL"},
	})
}
