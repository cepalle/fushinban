// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// vCenter and ESXi close a session after 30 minutes without a request. Each use prolongs ours.
	vmwareSessionTTL = 20 * time.Minute
	vmwarePageSize   = 100
	vmwareMaxPages   = 1000
)

type vmwareRef struct {
	Type string `xml:"type,attr"`
	ID   string `xml:",chardata"`
}

type vmwareService struct {
	RootFolder        vmwareRef `xml:"rootFolder"`
	PropertyCollector vmwareRef `xml:"propertyCollector"`
	ViewManager       vmwareRef `xml:"viewManager"`
	SessionManager    vmwareRef `xml:"sessionManager"`
	Name              string    `xml:"about>fullName"`
}

// vmwareClient speaks the web services of vSphere: a vCenter and a lone ESXi host answer the same way.
type vmwareClient struct {
	env      PluginEnv
	url      string
	insecure bool
	cookie   string
	service  vmwareService
}

type vmwareFault struct {
	Text   string `xml:"faultstring"`
	Detail struct {
		Kind struct {
			XMLName xml.Name
		} `xml:",any"`
	} `xml:"detail"`
}

func (f *vmwareFault) Error() string { return f.Text }

func (f *vmwareFault) is(kind string) bool {
	return strings.TrimSuffix(f.Detail.Kind.XMLName.Local, "Fault") == kind
}

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s)) //nolint:errcheck // a buffer never fails
	return b.String()
}

func (r vmwareRef) element(name string) string {
	return fmt.Sprintf(`<%s type="%s">%s</%s>`, name, xmlText(r.Type), xmlText(r.ID), name)
}

func (c *vmwareClient) call(ctx context.Context, method, params string, out any) error {
	body := `<?xml version="1.0" encoding="UTF-8"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soapenv:Body><` +
		method + ` xmlns="urn:vim25">` + params + `</` + method + `></soapenv:Body></soapenv:Envelope>`
	headers := map[string]string{"Content-Type": "text/xml; charset=utf-8", "SOAPAction": `"urn:vim25/6.0"`}
	if c.cookie != "" {
		headers["Cookie"] = c.cookie
	}
	status, respHeaders, data, _, err := doPluginHTTPRequest(ctx, c.env, c.insecure, http.MethodPost, c.url, headers, []byte(body))
	if err != nil {
		return err
	}
	for _, cookie := range (&http.Response{Header: respHeaders}).Cookies() {
		if cookie.Name == "vmware_soap_session" {
			c.cookie = cookie.Name + "=" + cookie.Value
		}
	}
	var envelope struct {
		Body struct {
			Fault   *vmwareFault `xml:"Fault"`
			Content []byte       `xml:",innerxml"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("HTTP %d is not an answer of vSphere", status)
	}
	if envelope.Body.Fault != nil {
		return envelope.Body.Fault
	}
	if status != http.StatusOK {
		return fmt.Errorf("HTTP %d", status)
	}
	if out == nil {
		return nil
	}
	return xml.Unmarshal(envelope.Body.Content, out)
}

func (c *vmwareClient) connect(ctx context.Context) error {
	var content struct {
		Service vmwareService `xml:"returnval"`
	}
	if err := c.call(ctx, "RetrieveServiceContent", `<_this type="ServiceInstance">ServiceInstance</_this>`, &content); err != nil {
		return err
	}
	c.service = content.Service
	return nil
}

func (c *vmwareClient) login(ctx context.Context, user, password string) error {
	c.cookie = ""
	return c.call(ctx, "Login", c.service.SessionManager.element("_this")+
		"<userName>"+xmlText(user)+"</userName><password>"+xmlText(password)+"</password>", nil)
}

type vmwareObject struct {
	Ref        vmwareRef        `xml:"obj"`
	Properties []vmwareProperty `xml:"propSet"`
}

type vmwareProperty struct {
	Name  string `xml:"name"`
	Value struct {
		Text  string `xml:",chardata"`
		Inner []byte `xml:",innerxml"`
	} `xml:"val"`
}

func (o vmwareObject) text(name string) string {
	for _, p := range o.Properties {
		if p.Name == name {
			return strings.TrimSpace(p.Value.Text)
		}
	}
	return ""
}

func (o vmwareObject) number(name string) float64 {
	v, _ := strconv.ParseFloat(o.text(name), 64) //nolint:errcheck // an absent property is zero
	return v
}

func (o vmwareObject) inner(name string) []byte {
	for _, p := range o.Properties {
		if p.Name == name {
			return p.Value.Inner
		}
	}
	return nil
}

func vmwarePropertySpec(kind string, properties []string) string {
	var b strings.Builder
	b.WriteString("<propSet><type>" + kind + "</type><all>false</all>")
	for _, p := range properties {
		b.WriteString("<pathSet>" + p + "</pathSet>")
	}
	b.WriteString("</propSet>")
	return b.String()
}

func (c *vmwareClient) retrieve(ctx context.Context, filter string) ([]vmwareObject, error) {
	type page struct {
		Token   string         `xml:"returnval>token"`
		Objects []vmwareObject `xml:"returnval>objects"`
	}
	collector := c.service.PropertyCollector.element("_this")
	var answer page
	if err := c.call(ctx, "RetrievePropertiesEx", fmt.Sprintf("%s<specSet>%s</specSet><options><maxObjects>%d</maxObjects></options>", collector, filter, vmwarePageSize), &answer); err != nil {
		return nil, err
	}
	objects := answer.Objects
	for range vmwareMaxPages {
		if answer.Token == "" {
			return objects, nil
		}
		token := answer.Token
		answer = page{}
		if err := c.call(ctx, "ContinueRetrievePropertiesEx", collector+"<token>"+xmlText(token)+"</token>", &answer); err != nil {
			return nil, err
		}
		objects = append(objects, answer.Objects...)
	}
	return nil, errors.New("too many objects")
}

// list reads the properties of every object of a kind, wherever it is in the inventory.
func (c *vmwareClient) list(ctx context.Context, kind string, properties ...string) ([]vmwareObject, error) {
	var view struct {
		Ref vmwareRef `xml:"returnval"`
	}
	if err := c.call(ctx, "CreateContainerView", c.service.ViewManager.element("_this")+c.service.RootFolder.element("container")+
		"<type>"+kind+"</type><recursive>true</recursive>", &view); err != nil {
		return nil, err
	}
	objects, err := c.retrieve(ctx, vmwarePropertySpec(kind, append([]string{"name"}, properties...))+
		"<objectSet>"+view.Ref.element("obj")+`<skip>true</skip><selectSet xsi:type="TraversalSpec"><name>view</name><type>ContainerView</type><path>view</path><skip>false</skip></selectSet></objectSet>`)
	// The session is kept for the next checks: a view left behind would stay in the memory of the server.
	dCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = c.call(dCtx, "DestroyView", view.Ref.element("_this"), nil) //nolint:errcheck // the session timeout is the fallback
	return objects, err
}

// names reads one property of each of the given objects, in one request.
func (c *vmwareClient) names(ctx context.Context, kind, property string, refs []vmwareRef) (map[vmwareRef]string, error) {
	var filter strings.Builder
	filter.WriteString(vmwarePropertySpec(kind, []string{property}))
	known := make(map[vmwareRef]string, len(refs))
	for _, ref := range refs {
		if _, ok := known[ref]; !ok {
			known[ref] = ref.ID
			filter.WriteString("<objectSet>" + ref.element("obj") + "</objectSet>")
		}
	}
	objects, err := c.retrieve(ctx, filter.String())
	for _, o := range objects {
		if name := o.text(property); name != "" {
			known[o.Ref] = name
		}
	}
	return known, err
}

func checkVMware(ctx context.Context, env PluginEnv, args []string) (int, string) {
	const check, label = "check_vmware", "VMWARE"
	fs := newCheckFlagSet(check)
	host := fs.String("H", "", "vCenter or ESXi hostname")
	port := fs.Int("p", 443, "port")
	insecure := fs.Bool("k", false, "skip TLS verification")
	user := fs.String("U", "", "user")
	fs.StringVar(user, "user", "", "user")
	password := fs.String("password", "", "password")
	mode := fs.String("mode", "host", "host|cpu|memory|datastore|vm|snapshots|alarms")
	name := fs.String("name", "", "only the objects with this name (* and ? allowed)")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - %s args: %v", check, err)
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 || *user == "" {
		return probeResultf(3, "", "UNKNOWN - %s requires -H, -p (1..65535) and -U", check)
	}
	if _, err := path.Match(*name, ""); err != nil {
		return probeResultf(3, "", "UNKNOWN - %s invalid --name %q", check, *name)
	}
	probe := vmwareProbe{name: *name, now: env.clockOrReal().Now(), report: gaugeReport{check: check, label: label, warn: *warnRaw, crit: *critRaw}}
	run, ok := map[string]func(context.Context, *vmwareClient) error{
		"host": probe.host, "cpu": probe.cpu, "memory": probe.memory, "datastore": probe.datastore,
		"vm": probe.vm, "snapshots": probe.snapshots, "alarms": probe.alarms,
	}[strings.ToLower(strings.TrimSpace(*mode))]
	if !ok {
		return probeResultf(3, "", "UNKNOWN - %s unsupported mode %q (host|cpu|memory|datastore|vm|snapshots|alarms)", check, *mode)
	}

	client := &vmwareClient{env: env, url: "https://" + net.JoinHostPort(*host, strconv.Itoa(*port)) + "/sdk", insecure: *insecure}
	if err := client.connect(ctx); err != nil {
		return probeResultf(2, "", "%s CRITICAL - %s does not answer: %v", label, *host, err)
	}
	// One session serves every check of the same server: opening one each time would flood its event log.
	cache := env.cloudCacheOrInit()
	sessions := cache.vmwareSessions
	key := tokenCacheKey(client.url, *user, *password)
	cached, reused := sessions.get(key, probe.now)
	if reused {
		client.cookie = cached
	} else if fail := client.signInCached(ctx, cache, key, "", *user, *password); fail != nil {
		return fail.code, fail.output
	}
	err := run(ctx, client)
	if fault, ok := errors.AsType[*vmwareFault](err); ok && reused && fault.is("NotAuthenticated") {
		if fail := client.signInCached(ctx, cache, key, cached, *user, *password); fail != nil {
			return fail.code, fail.output
		}
		probe.report = gaugeReport{check: check, label: label, warn: *warnRaw, crit: *critRaw}
		err = run(ctx, client)
	}
	if err != nil {
		if fault, ok := errors.AsType[*vmwareFault](err); ok && fault.is("NoPermission") {
			return probeResultf(3, "", "UNKNOWN - %s %s: %s may not read this: %v", check, *mode, *user, err)
		}
		return probeResultf(2, "", "%s CRITICAL - %s %s: %v", label, *host, *mode, err)
	}
	sessions.set(key, client.cookie, probe.now.Add(vmwareSessionTTL), probe.now)
	if probe.seen == 0 {
		if *name != "" {
			return probeResultf(2, "", "%s CRITICAL - nothing is named %q", label, *name)
		}
		return probeResultf(3, "", "UNKNOWN - %s %s found nothing to check: does %s have the read-only role on the whole inventory?", check, *mode, *user)
	}
	return probe.report.result()
}

// signInCached serializes concurrent vSphere logins for the same target/user via
// singleflight so cold checks or expired sessions do not race to open duplicate sessions.
func (c *vmwareClient) signInCached(ctx context.Context, cache *cloudPluginCache, key, staleCookie, user, password string) *probeFailure {
	sfKey := key
	if staleCookie != "" {
		sfKey = "relogin:" + key + ":" + staleCookie
	}
	cookie, err := singleflightDo(ctx, &cache.vmwareSF, sfKey, func(sfCtx context.Context) (string, error) {
		reqNow := c.env.clockOrReal().Now()
		if cur, ok := cache.vmwareSessions.get(key, reqNow); ok && cur != staleCookie {
			return cur, nil
		}
		loginClient := *c
		if err := loginClient.login(sfCtx, user, password); err != nil {
			return "", err
		}
		cache.vmwareSessions.set(key, loginClient.cookie, reqNow.Add(vmwareSessionTTL), reqNow)
		return loginClient.cookie, nil
	})
	if err != nil {
		return newProbeFailure(probeResultf(2, "", "VMWARE CRITICAL - %s cannot sign in: %v", user, err))
	}
	c.cookie = cookie
	return nil
}

type vmwareProbe struct {
	name   string
	now    time.Time
	seen   int
	report gaugeReport
}

func (p *vmwareProbe) wants(name string) bool {
	if p.name == "" || p.name == name {
		return true
	}
	ok, _ := path.Match(p.name, name) //nolint:errcheck // the pattern was checked with the options
	return ok
}

func (p *vmwareProbe) each(ctx context.Context, c *vmwareClient, kind string, properties []string, fn func(name string, o vmwareObject)) error {
	objects, err := c.list(ctx, kind, properties...)
	if err != nil {
		return err
	}
	p.seen = 0
	for _, o := range objects {
		name := o.text("name")
		if !p.wants(name) {
			continue
		}
		p.seen++
		fn(name, o)
	}
	return nil
}

// vmwareColors are the states of an object: gray means that vSphere has no data.
var vmwareColors = map[string]int{"green": 0, "gray": 0, "yellow": 1, "red": 2}

func (p *vmwareProbe) host(ctx context.Context, c *vmwareClient) error {
	return p.each(ctx, c, "HostSystem", []string{"runtime.connectionState", "runtime.inMaintenanceMode", "summary.overallStatus"}, func(name string, o vmwareObject) {
		state, color := o.text("runtime.connectionState"), o.text("summary.overallStatus")
		switch {
		case state != "connected":
			p.report.note(2, fmt.Sprintf("%s is %s", name, state))
		case o.text("runtime.inMaintenanceMode") == "true":
			p.report.note(1, name+" is in maintenance mode")
		default:
			p.report.note(stateSeverity(vmwareColors, color), fmt.Sprintf("%s is connected, status %s", name, color))
		}
	})
}

func (p *vmwareProbe) usage(ctx context.Context, c *vmwareClient, perf string, properties []string, measure func(o vmwareObject) (used, total float64, unit string)) error {
	p.report.warn, p.report.crit = orDefault(p.report.warn, "80"), orDefault(p.report.crit, "90")
	return p.each(ctx, c, "HostSystem", append(properties, "runtime.connectionState"), func(name string, o vmwareObject) {
		used, total, unit := measure(o)
		// A host that vCenter cannot reach keeps its last figures: they say nothing any more.
		if state := o.text("runtime.connectionState"); state != "connected" || total <= 0 {
			p.report.note(3, fmt.Sprintf("%s is %s: no measurement", name, state))
			return
		}
		pct := percent(used, total)
		p.report.add(gauge{name: name + "_" + perf, unit: "%", value: pct, max: "100", text: fmt.Sprintf("%s uses %.1f%% of its %s (%.0f/%.0f %s)", name, pct, perf, used, total, unit)})
	})
}

func (p *vmwareProbe) cpu(ctx context.Context, c *vmwareClient) error {
	return p.usage(ctx, c, "cpu", []string{"summary.quickStats.overallCpuUsage", "summary.hardware.cpuMhz", "summary.hardware.numCpuCores"}, func(o vmwareObject) (used, total float64, unit string) {
		return o.number("summary.quickStats.overallCpuUsage"), o.number("summary.hardware.cpuMhz") * o.number("summary.hardware.numCpuCores"), "MHz"
	})
}

func (p *vmwareProbe) memory(ctx context.Context, c *vmwareClient) error {
	return p.usage(ctx, c, "memory", []string{"summary.quickStats.overallMemoryUsage", "summary.hardware.memorySize"}, func(o vmwareObject) (used, total float64, unit string) {
		return o.number("summary.quickStats.overallMemoryUsage"), o.number("summary.hardware.memorySize") / (1 << 20), "MB"
	})
}

func (p *vmwareProbe) datastore(ctx context.Context, c *vmwareClient) error {
	p.report.warn, p.report.crit = orDefault(p.report.warn, "80"), orDefault(p.report.crit, "90")
	return p.each(ctx, c, "Datastore", []string{"summary.accessible", "summary.capacity", "summary.freeSpace"}, func(name string, o vmwareObject) {
		if o.text("summary.accessible") != "true" {
			p.report.note(2, name+" is not accessible")
			return
		}
		total, free := o.number("summary.capacity"), o.number("summary.freeSpace")
		pct := percent(total-free, total)
		p.report.add(gauge{name: name, unit: "%", value: pct, max: "100", text: fmt.Sprintf("%s is %.1f%% full (%.1f GB free)", name, pct, free/(1<<30))})
	})
}

func (p *vmwareProbe) vm(ctx context.Context, c *vmwareClient) error {
	return p.each(ctx, c, "VirtualMachine", []string{"runtime.powerState", "runtime.connectionState", "guestHeartbeatStatus", "config.template"}, func(name string, o vmwareObject) {
		if o.text("config.template") == "true" {
			if p.name == "" {
				return
			}
			p.report.note(3, name+" is a template")
			return
		}
		power, link, beat := o.text("runtime.powerState"), o.text("runtime.connectionState"), o.text("guestHeartbeatStatus")
		switch {
		case link != "" && link != "connected":
			p.report.note(2, fmt.Sprintf("%s is %s", name, link))
		case power != "poweredOn" && p.name == "":
			// Without a name, a machine that is off was probably switched off on purpose.
			p.report.note(0, name+" is "+power)
		case power != "poweredOn":
			p.report.note(2, name+" is "+power)
		default:
			// Gray: VMware Tools are not installed, so there is no heartbeat to judge.
			p.report.note(stateSeverity(vmwareColors, orDefault(beat, "gray")), fmt.Sprintf("%s is on, heartbeat %s", name, orDefault(beat, "gray")))
		}
	})
}

type vmwareSnapshot struct {
	Name     string           `xml:"name"`
	Created  time.Time        `xml:"createTime"`
	Children []vmwareSnapshot `xml:"childSnapshotList"`
}

func (p *vmwareProbe) snapshots(ctx context.Context, c *vmwareClient) error {
	p.report.warn, p.report.crit = orDefault(p.report.warn, "3"), orDefault(p.report.crit, "7")
	oldest, count := 0.0, 0
	err := p.each(ctx, c, "VirtualMachine", []string{"snapshot"}, func(name string, o vmwareObject) {
		inner := o.inner("snapshot")
		if len(inner) == 0 {
			return
		}
		var tree struct {
			Roots []vmwareSnapshot `xml:"rootSnapshotList"`
		}
		if err := xml.Unmarshal([]byte("<s>"+string(inner)+"</s>"), &tree); err != nil {
			p.report.note(3, fmt.Sprintf("%s: unreadable snapshots", name))
			return
		}
		pending := tree.Roots
		for len(pending) > 0 {
			snapshot := pending[0]
			pending = append(pending[1:], snapshot.Children...)
			days := max(p.now.Sub(snapshot.Created).Hours()/24, 0)
			count++
			oldest = max(oldest, days)
			code, _, _, wl, cl, err := evalNumericRanges(days, p.report.warn, p.report.crit)
			if err != nil {
				p.report.err = err
				return
			}
			p.report.note(code, fmt.Sprintf("snapshot %q of %s is %.1f days old%s", snapshot.Name, name, days, thresholdNote(code, wl, cl)))
		}
	})
	if err != nil {
		return err
	}
	if count == 0 {
		p.report.note(0, "no snapshot")
	}
	_, wp, cp, _, _, rangeErr := evalNumericRanges(oldest, p.report.warn, p.report.crit)
	if rangeErr != nil {
		p.report.err = rangeErr
	}
	p.report.perf = append(p.report.perf, fmt.Sprintf("oldest_days=%.2f;%s;%s;0", oldest, wp, cp), fmt.Sprintf("snapshots=%d;;;0", count))
	return nil
}

func (p *vmwareProbe) alarms(ctx context.Context, c *vmwareClient) error {
	root, err := c.retrieve(ctx, vmwarePropertySpec(c.service.RootFolder.Type, []string{"triggeredAlarmState"})+
		"<objectSet>"+c.service.RootFolder.element("obj")+"</objectSet>")
	if err != nil {
		return err
	}
	type alarmState struct {
		Entity       vmwareRef `xml:"entity"`
		Alarm        vmwareRef `xml:"alarm"`
		Color        string    `xml:"overallStatus"`
		Acknowledged bool      `xml:"acknowledged"`
	}
	var triggered struct {
		States []alarmState `xml:"AlarmState"`
	}
	if len(root) > 0 {
		if err := xml.Unmarshal([]byte("<s>"+string(root[0].inner("triggeredAlarmState"))+"</s>"), &triggered); err != nil {
			return fmt.Errorf("unreadable alarms: %w", err)
		}
	}
	// An acknowledged alarm is known: the person who acknowledged it takes care of it.
	active := slices.DeleteFunc(triggered.States, func(s alarmState) bool {
		return s.Acknowledged || stateSeverity(vmwareColors, s.Color) == 0
	})
	var entityNames, alarmNames map[vmwareRef]string
	if len(active) > 0 {
		var entities, alarms []vmwareRef
		for _, s := range active {
			entities, alarms = append(entities, s.Entity), append(alarms, s.Alarm)
		}
		if entityNames, err = c.names(ctx, "ManagedEntity", "name", entities); err != nil {
			return err
		}
		if alarmNames, err = c.names(ctx, "Alarm", "info.name", alarms); err != nil {
			return err
		}
	}
	p.seen = 1
	red, yellow := 0, 0
	for _, s := range active {
		name := entityNames[s.Entity]
		if !p.wants(name) {
			continue
		}
		severity := stateSeverity(vmwareColors, s.Color)
		if severity == 2 {
			red++
		} else {
			yellow++
		}
		p.report.note(severity, name+": "+alarmNames[s.Alarm])
	}
	if red+yellow == 0 {
		p.report.note(0, "no alarm")
	}
	p.report.perf = append(p.report.perf, fmt.Sprintf("red=%d;;;0", red), fmt.Sprintf("yellow=%d;;;0", yellow))
	return nil
}
