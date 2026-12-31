// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	ntlmssp "github.com/Azure/go-ntlmssp"

	"github.com/cepalle/shinken-go/internal/netguard"
)

const (
	winrmMaxRows      = 10_000
	winrmEnumerate    = "http://schemas.xmlsoap.org/ws/2004/09/enumeration/Enumerate"
	winrmPull         = "http://schemas.xmlsoap.org/ws/2004/09/enumeration/Pull"
	winrmNamespaceURI = "http://schemas.microsoft.com/wbem/wsman/1/wmi/"
)

// winrmClient reads the management data of Windows (WMI) through its remote management service.
type winrmClient struct {
	url, namespace string
	user, password string
	http           *http.Client
}

func newWinRMClient(env PluginEnv, url, namespace, user, password, auth string, insecure bool) *winrmClient {
	tr := netguard.NewTransport(env.Policy, insecure)
	tr.DialContext = env.dialerOrDefault().DialContext
	// NTLM signs in one connection, not one request: the connection must stay the same during the
	// exchange, never serve another user, and HTTP/2 would share it.
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	var rt http.RoundTripper = tr
	if auth == "ntlm" {
		rt = ntlmssp.Negotiator{RoundTripper: tr}
	}
	client := netguard.NewHTTPClientWithTransport(env.Policy, rt, 0)
	client.Timeout = 0
	return &winrmClient{url: url, namespace: namespace, user: user, password: password, http: client}
}

type winrmRow map[string]string

type winrmNode struct {
	XMLName  xml.Name
	Text     string      `xml:",chardata"`
	Children []winrmNode `xml:",any"`
}

func (n *winrmNode) find(name string) *winrmNode {
	if n.XMLName.Local == name {
		return n
	}
	for i := range n.Children {
		if found := n.Children[i].find(name); found != nil {
			return found
		}
	}
	return nil
}

func (n *winrmNode) allText() string {
	text := strings.TrimSpace(n.Text)
	for i := range n.Children {
		if t := n.Children[i].allText(); t != "" {
			text = strings.TrimSpace(text + " " + t)
		}
	}
	return text
}

func (c *winrmClient) request(ctx context.Context, action, body string) (*winrmNode, error) {
	envelope := `<?xml version="1.0" encoding="UTF-8"?><s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:n="http://schemas.xmlsoap.org/ws/2004/09/enumeration" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd"><s:Header>` +
		`<a:To>` + xmlText(c.url) + `</a:To>` +
		`<w:ResourceURI s:mustUnderstand="true">` + winrmNamespaceURI + xmlText(c.namespace) + `/*</w:ResourceURI>` +
		`<a:ReplyTo><a:Address s:mustUnderstand="true">http://schemas.xmlsoap.org/ws/2004/08/addressing/role/anonymous</a:Address></a:ReplyTo>` +
		`<a:Action s:mustUnderstand="true">` + action + `</a:Action>` +
		`<w:MaxEnvelopeSize s:mustUnderstand="true">153600</w:MaxEnvelopeSize>` +
		`<a:MessageID>uuid:` + rand.Text() + `</a:MessageID>` +
		`<w:OperationTimeout>PT30S</w:OperationTimeout>` +
		`</s:Header><s:Body>` + body + `</s:Body></s:Envelope>`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader([]byte(envelope)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/soap+xml;charset=UTF-8")
	req.SetBasicAuth(c.user, c.password)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New(sanitizeHTTPError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%s is refused (accepted: %s)", c.user, orDefault(strings.Join(resp.Header.Values("WWW-Authenticate"), ", "), "nothing"))
	}
	var root winrmNode
	if err := xml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("HTTP %d is not an answer of WinRM", resp.StatusCode)
	}
	if fault := root.find("Fault"); fault != nil {
		return nil, errors.New(orDefault(winrmFaultText(fault), "unknown error"))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return &root, nil
}

func winrmFaultText(fault *winrmNode) string {
	for _, name := range []string{"Message", "Reason"} {
		if n := fault.find(name); n != nil {
			if text := n.allText(); text != "" {
				return truncateSnippet(text, 200)
			}
		}
	}
	return ""
}

// wqlQuotes writes the quotes of a query as they are. Windows cuts it at the first one written as a
// character reference.
var wqlQuotes = strings.NewReplacer("&#39;", "'", "&#34;", `"`)

// query runs a WQL query and returns its rows.
func (c *winrmClient) query(ctx context.Context, wql string) ([]winrmRow, error) {
	root, err := c.request(ctx, winrmEnumerate, `<n:Enumerate><w:OptimizeEnumeration/><w:MaxElements>200</w:MaxElements><w:Filter Dialect="http://schemas.microsoft.com/wbem/wsman/1/WQL">`+wqlQuotes.Replace(xmlText(wql))+`</w:Filter></n:Enumerate>`)
	var rows []winrmRow
	for {
		if err != nil {
			return nil, err
		}
		if items := root.find("Items"); items != nil {
			for i := range items.Children {
				row := winrmRow{}
				for j := range items.Children[i].Children {
					property := &items.Children[i].Children[j]
					row[strings.ToLower(property.XMLName.Local)] = property.allText()
				}
				rows = append(rows, row)
			}
		}
		next := root.find("EnumerationContext")
		if root.find("EndOfSequence") != nil || next == nil || strings.TrimSpace(next.Text) == "" {
			return rows, nil
		}
		if len(rows) > winrmMaxRows {
			return nil, errors.New("too many results")
		}
		root, err = c.request(ctx, winrmPull, `<n:Pull><n:EnumerationContext>`+xmlText(strings.TrimSpace(next.Text))+`</n:EnumerationContext><n:MaxElements>200</n:MaxElements></n:Pull>`)
	}
}

func (r winrmRow) number(name string) float64 {
	v, _ := strconv.ParseFloat(r[strings.ToLower(name)], 64) //nolint:errcheck // an absent property is zero
	return v
}

func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, err := path.Match(strings.ToLower(p), strings.ToLower(name)); ok && err == nil {
			return true
		}
	}
	return false
}

func checkWinRM(ctx context.Context, env PluginEnv, args []string) (int, string) {
	const check, label = "check_winrm", "WINDOWS"
	fs := flag.NewFlagSet(check, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "Windows hostname")
	port := fs.Int("p", 0, "port (default 5986, or 5985 with --plain)")
	plain := fs.Bool("plain", false, "use HTTP instead of HTTPS")
	insecure := fs.Bool("k", false, "skip TLS verification")
	user := fs.String("U", "", `user: name, DOMAIN\name or name@domain`)
	fs.StringVar(user, "user", "", "user")
	password := fs.String("password", "", "password")
	auth := fs.String("auth", "ntlm", "ntlm|basic")
	mode := fs.String("mode", "cpu", "cpu|memory|disk|services|uptime|query")
	name := fs.String("name", "", "comma-separated disks or services (* and ? allowed)")
	exclude := fs.String("exclude", "", "comma-separated disks or services to ignore (* and ? allowed)")
	query := fs.String("query", "", "WQL query, for --mode query")
	metric := fs.String("metric", "", "property to compare, for --mode query")
	namespace := fs.String("namespace", "root/cimv2", "WMI namespace, for --mode query")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - %s args: %v", check, err)
	}
	scheme := "https"
	if *plain {
		scheme = "http"
	}
	if *port == 0 {
		*port = map[bool]int{false: 5986, true: 5985}[*plain]
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 || *user == "" {
		return probeResultf(3, "", "UNKNOWN - %s requires -H, -p (1..65535) and -U", check)
	}
	if *auth != "ntlm" && *auth != "basic" {
		return probeResultf(3, "", "UNKNOWN - %s unsupported --auth %q (ntlm|basic)", check, *auth)
	}
	target := scheme + "://" + net.JoinHostPort(*host, strconv.Itoa(*port)) + "/wsman"
	if _, err := env.Policy.ValidateURL(target); err != nil {
		return probeResultf(3, "", "UNKNOWN - %s %v", check, sanitizeHTTPError(err))
	}
	client := newWinRMClient(env, target, strings.Trim(strings.ReplaceAll(*namespace, `\`, "/"), "/"), *user, *password, *auth, *insecure)
	defer client.http.CloseIdleConnections()

	wanted, ignored := splitCommaList(*name), splitCommaList(*exclude)
	report := gaugeReport{check: check, label: label, warn: *warnRaw, crit: *critRaw}
	failed := func(err error) (int, string) {
		return probeResultf(2, "", "%s CRITICAL - %s: %v", label, *host, err)
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "cpu":
		report.warn, report.crit = orDefault(*warnRaw, "85"), orDefault(*critRaw, "95")
		rows, err := client.query(ctx, "SELECT PercentProcessorTime FROM Win32_PerfFormattedData_PerfOS_Processor WHERE Name='_Total'")
		if err != nil {
			return failed(err)
		}
		if len(rows) == 0 {
			return probeResultf(3, "", "UNKNOWN - %s: Windows gave no processor counter", check)
		}
		load := rows[0].number("PercentProcessorTime")
		report.add(gauge{name: "cpu", unit: "%", value: load, max: "100", text: fmt.Sprintf("processor %.0f%% busy", load)})

	case "memory":
		report.warn, report.crit = orDefault(*warnRaw, "85"), orDefault(*critRaw, "95")
		rows, err := client.query(ctx, "SELECT TotalVisibleMemorySize, FreePhysicalMemory FROM Win32_OperatingSystem")
		if err != nil {
			return failed(err)
		}
		if len(rows) == 0 || rows[0].number("TotalVisibleMemorySize") <= 0 {
			return probeResultf(3, "", "UNKNOWN - %s: Windows gave no memory size", check)
		}
		total, free := rows[0].number("TotalVisibleMemorySize"), rows[0].number("FreePhysicalMemory")
		pct := percent(total-free, total)
		report.add(gauge{name: "memory", unit: "%", value: pct, max: "100", text: fmt.Sprintf("memory %.1f%% used (%.1f of %.1f GB)", pct, (total-free)/(1<<20), total/(1<<20))})

	case "disk":
		report.warn, report.crit = orDefault(*warnRaw, "80"), orDefault(*critRaw, "90")
		rows, err := client.query(ctx, "SELECT DeviceID, Size, FreeSpace FROM Win32_LogicalDisk WHERE DriveType=3")
		if err != nil {
			return failed(err)
		}
		found := 0
		for _, row := range rows {
			disk, total, free := row["deviceid"], row.number("Size"), row.number("FreeSpace")
			letter := strings.TrimSuffix(disk, ":")
			if len(wanted) > 0 && !matchAny(wanted, disk) && !matchAny(wanted, letter) || matchAny(ignored, disk) || matchAny(ignored, letter) {
				continue
			}
			// A volume locked by BitLocker or not formatted has no size.
			if total <= 0 && len(wanted) == 0 {
				continue
			}
			found++
			pct := percent(total-free, total)
			report.add(gauge{name: "disk_" + letter, unit: "%", value: pct, max: "100", text: fmt.Sprintf("%s %.1f%% full (%.1f GB free)", disk, pct, free/(1<<30))})
		}
		if found == 0 {
			return probeResultf(2, "", "%s CRITICAL - no such disk", label)
		}

	case "services":
		rows, err := client.query(ctx, "SELECT Name, State, StartMode, ExitCode FROM Win32_Service")
		if err != nil {
			return failed(err)
		}
		stopped, checked := 0, 0
		for _, row := range rows {
			service, running := row["name"], strings.EqualFold(row["state"], "Running")
			if matchAny(ignored, service) || len(wanted) > 0 && !matchAny(wanted, service) || len(wanted) == 0 && !strings.EqualFold(row["startmode"], "Auto") {
				continue
			}
			checked++
			// Many automatic services stop once their work is done. Only those that ended with an
			// error are a problem, unless the command names them.
			if running || len(wanted) == 0 && row.number("ExitCode") == 0 {
				continue
			}
			stopped++
			report.note(2, fmt.Sprintf("service %s is %s", service, strings.ToLower(row["state"])))
		}
		for _, pattern := range wanted {
			if !strings.ContainsAny(pattern, "*?[") && !hasService(rows, pattern) {
				stopped++
				report.note(2, fmt.Sprintf("service %s does not exist", pattern))
			}
		}
		if stopped == 0 {
			report.note(0, fmt.Sprintf("%d services checked", checked))
		}
		report.perf = append(report.perf, fmt.Sprintf("stopped=%d;;;0;%d", stopped, checked+stopped))

	case "uptime":
		rows, err := client.query(ctx, "SELECT LastBootUpTime, LocalDateTime FROM Win32_OperatingSystem")
		if err != nil {
			return failed(err)
		}
		if len(rows) == 0 {
			return probeResultf(3, "", "UNKNOWN - %s: Windows gave no start time", check)
		}
		boot, bootErr := time.Parse(time.RFC3339Nano, rows[0]["lastbootuptime"])
		now, nowErr := time.Parse(time.RFC3339Nano, rows[0]["localdatetime"])
		if err := errors.Join(bootErr, nowErr); err != nil {
			return probeResultf(3, "", "UNKNOWN - %s: unreadable start time: %v", check, err)
		}
		up := max(now.Sub(boot), 0).Truncate(time.Second)
		report.add(gauge{name: "uptime", unit: "s", value: up.Seconds(), text: "started " + up.String() + " ago"})

	case "query":
		if strings.TrimSpace(*query) == "" {
			return probeResultf(3, "", "UNKNOWN - %s --mode query requires --query", check)
		}
		rows, err := client.query(ctx, *query)
		if err != nil {
			return failed(err)
		}
		if *metric == "" {
			report.add(gauge{name: "rows", value: float64(len(rows)), text: fmt.Sprintf("%d results", len(rows))})
			break
		}
		if len(rows) == 0 {
			return probeResultf(3, "", "UNKNOWN - %s: the query has no result", check)
		}
		for _, row := range rows {
			raw, ok := row[strings.ToLower(*metric)]
			value, err := strconv.ParseFloat(raw, 64)
			if !ok || err != nil {
				return probeResultf(3, "", "UNKNOWN - %s: %s is not a number in the results (%q)", check, *metric, truncateSnippet(raw, 40))
			}
			title, item := *metric, orDefault(row["name"], row["deviceid"])
			if len(rows) > 1 && item != "" {
				title = item + "_" + *metric
			}
			report.add(gauge{name: title, value: value, text: fmt.Sprintf("%s=%s", title, formatNumber(value))})
		}

	default:
		return probeResultf(3, "", "UNKNOWN - %s unsupported mode %q (cpu|memory|disk|services|uptime|query)", check, *mode)
	}
	return report.result()
}

func hasService(rows []winrmRow, name string) bool {
	for _, row := range rows {
		if strings.EqualFold(row["name"], name) {
			return true
		}
	}
	return false
}

func splitCommaList(raw string) []string {
	var out []string
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
