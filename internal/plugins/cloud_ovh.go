// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/sha1" // #nosec G505 -- OVHcloud API v1 protocol requires SHA-1 request signature
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ovhStatusURL = "https://www.status-ovhcloud.com/api/v2/summary.json"

type ovhClockOffset struct {
	delta     int64
	expiresAt time.Time
}

var (
	ovhClockMu      sync.Mutex
	ovhClockOffsets = make(map[string]ovhClockOffset)
)

func resolveOVHEndpoint(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "ovh-eu":
		return "https://eu.api.ovh.com/1.0"
	case "ovh-ca":
		return "https://ca.api.ovh.com/1.0"
	case "ovh-us":
		return "https://api.us.ovhcloud.com/1.0"
	default:
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

func ovhSignature(appSecret, consumerKey, method, fullURL, body string, tstamp int64) string {
	raw := fmt.Sprintf("%s+%s+%s+%s+%s+%d", appSecret, consumerKey, strings.ToUpper(method), fullURL, body, tstamp)
	sum := sha1.Sum([]byte(raw)) // #nosec G401 -- mandated by OVHcloud API v1 spec
	return "$1$" + hex.EncodeToString(sum[:])
}

func ovhTimestamp(ctx context.Context, env PluginEnv, insecure bool, baseURL string) int64 {
	now := env.clockOrReal().Now().UTC()
	ovhClockMu.Lock()
	if ent, ok := ovhClockOffsets[baseURL]; ok && now.Before(ent.expiresAt) {
		delta := ent.delta
		ovhClockMu.Unlock()
		return now.Unix() + delta
	}
	ovhClockMu.Unlock()

	code, _, body, _, err := doCloudRequest(ctx, env, insecure, http.MethodGet, baseURL+"/auth/time", map[string]string{
		"Accept": "application/json",
	}, nil)
	if err != nil || code != http.StatusOK {
		return now.Unix()
	}
	serverUnix, pErr := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if pErr != nil {
		return now.Unix()
	}
	delta := serverUnix - now.Unix()
	ovhClockMu.Lock()
	if len(ovhClockOffsets) >= 64 {
		clear(ovhClockOffsets)
	}
	ovhClockOffsets[baseURL] = ovhClockOffset{delta: delta, expiresAt: now.Add(ovhClockCacheTTL)}
	ovhClockMu.Unlock()
	return serverUnix
}

func checkOVH(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_ovh", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|me|instance|dbaas|kube|dedicated|vps|domain")
	endpointFlag := fs.String("endpoint", "ovh-eu", "ovh-eu|ovh-ca|ovh-us or custom base URL")
	appKeyFlag := fs.String("app-key", "", "OVH application key (env OVH_APPLICATION_KEY)")
	appSecretFlag := fs.String("app-secret", "", "OVH application secret (env OVH_APPLICATION_SECRET)")
	consumerKeyFlag := fs.String("consumer-key", "", "OVH consumer key (env OVH_CONSUMER_KEY)")
	bearerFlag := fs.String("bearer-token", "", "OVH OAuth2 bearer token (env OVH_BEARER_TOKEN)")
	project := fs.String("project", "", "Public Cloud project ID")
	instanceID := fs.String("instance-id", "", "Public Cloud instance ID")
	engine := fs.String("engine", "postgresql", "DBaaS engine (default postgresql)")
	serviceID := fs.String("service-id", "", "DBaaS service ID")
	clusterID := fs.String("cluster-id", "", "Managed Kubernetes cluster ID")
	server := fs.String("server", "", "Dedicated server name")
	vps := fs.String("vps", "", "VPS name")
	domain := fs.String("domain", "", "Domain name")
	component := fs.String("component", "", "component filter for --mode status")
	warnRaw := fs.String("w", "", "warning days before domain expiry (default 30)")
	critRaw := fs.String("c", "", "critical days before domain expiry (default 7)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_ovh args: %v", err)
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	if m == "status" {
		target := ovhStatusURL
		ep := strings.TrimSpace(*endpointFlag)
		if hasHTTPPrefix(ep) {
			target = ep
		}
		return evalStatuspageV2(ctx, env, *insecure, target, *component, "OVH")
	}

	baseURL := resolveOVHEndpoint(*endpointFlag)
	bearer := envFallback(*bearerFlag, "OVH_BEARER_TOKEN")
	appKey := envFallback(*appKeyFlag, "OVH_APPLICATION_KEY")
	appSecret := envFallback(*appSecretFlag, "OVH_APPLICATION_SECRET")
	consumerKey := envFallback(*consumerKeyFlag, "OVH_CONSUMER_KEY")
	if bearer == "" && (appKey == "" || appSecret == "" || consumerKey == "") {
		return 3, "UNKNOWN - check_ovh requires --app-key/--app-secret/--consumer-key or --bearer-token"
	}

	ovhGet := func(apiPath string) (int, []byte, float64, error) {
		fullURL := baseURL + apiPath
		hdrs := map[string]string{"Accept": "application/json"}
		if bearer != "" {
			hdrs["Authorization"] = "Bearer " + bearer
		} else {
			ts := ovhTimestamp(ctx, env, *insecure, baseURL)
			hdrs["X-Ovh-Application"] = appKey
			hdrs["X-Ovh-Consumer"] = consumerKey
			hdrs["X-Ovh-Timestamp"] = strconv.FormatInt(ts, 10)
			hdrs["X-Ovh-Signature"] = ovhSignature(appSecret, consumerKey, http.MethodGet, fullURL, "", ts)
		}
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, fullURL, hdrs, nil)
		return code, body, elapsedMs, err
	}

	switch m {
	case "me":
		code, body, elapsedMs, err := ovhGet("/me")
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - /me %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - /me HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Nichandle  string `json:"nichandle"`
			Subsidiary string `json:"ovhSubsidiary"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid /me JSON: %v", err)
		}
		return 0, fmt.Sprintf("OVH OK - /me nichandle=%s subsidiary=%s (%.1fms) | time=%.2fms", out.Nichandle, out.Subsidiary, elapsedMs, elapsedMs)

	case "instance":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_ovh --mode instance requires --project and --instance-id"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/cloud/project/%s/instance/%s", url.PathEscape(*project), url.PathEscape(*instanceID)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - instance %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - instance HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Region string `json:"region"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid instance JSON: %v", err)
		}
		switch strings.ToUpper(out.Status) {
		case "ACTIVE":
			return 0, fmt.Sprintf("OVH OK - instance %s ACTIVE (%s, %.1fms) | time=%.2fms", out.Name, out.Region, elapsedMs, elapsedMs)
		case "BUILD", "REBUILD", "REBOOT", "HARD_REBOOT", "MIGRATING", "RESIZE", "RESCUE":
			return 1, fmt.Sprintf("OVH WARNING - instance %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("OVH CRITICAL - instance %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		}

	case "dbaas":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*serviceID) == "" {
			return 3, "UNKNOWN - check_ovh --mode dbaas requires --project and --service-id"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/cloud/project/%s/database/%s/%s",
			url.PathEscape(*project), url.PathEscape(*engine), url.PathEscape(*serviceID)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - dbaas %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - dbaas HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Description string `json:"description"`
			Status      string `json:"status"`
			Engine      string `json:"engine"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid dbaas JSON: %v", err)
		}
		switch strings.ToUpper(out.Status) {
		case "READY":
			return 0, fmt.Sprintf("OVH OK - dbaas %s (%s) READY | time=%.2fms", *serviceID, out.Engine, elapsedMs)
		case "CREATING", "UPDATING", "REBUILDING", "LOCKED", "LOCKED_UPDATING", "RESTORING":
			return 1, fmt.Sprintf("OVH WARNING - dbaas %s status=%s | time=%.2fms", *serviceID, out.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("OVH CRITICAL - dbaas %s status=%s | time=%.2fms", *serviceID, out.Status, elapsedMs)
		}

	case "kube":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*clusterID) == "" {
			return 3, "UNKNOWN - check_ovh --mode kube requires --project and --cluster-id"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/cloud/project/%s/kube/%s", url.PathEscape(*project), url.PathEscape(*clusterID)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - kube %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - kube HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Region string `json:"region"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid kube JSON: %v", err)
		}
		switch strings.ToUpper(out.Status) {
		case "READY":
			return 0, fmt.Sprintf("OVH OK - kube %s READY (%s) | time=%.2fms", out.Name, out.Region, elapsedMs)
		case "INSTALLING", "UPDATING", "RESETTING", "REOPENING":
			return 1, fmt.Sprintf("OVH WARNING - kube %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("OVH CRITICAL - kube %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		}

	case "dedicated":
		if strings.TrimSpace(*server) == "" {
			return 3, "UNKNOWN - check_ovh --mode dedicated requires --server"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/dedicated/server/%s", url.PathEscape(*server)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - dedicated %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - dedicated HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name            string `json:"name"`
			State           string `json:"state"`
			MonitoringState string `json:"monitoring"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid dedicated JSON: %v", err)
		}
		switch strings.ToLower(out.State) {
		case "ok":
			return 0, fmt.Sprintf("OVH OK - dedicated %s state=ok | time=%.2fms", out.Name, elapsedMs)
		case "hacked", "hacked_blocked":
			return 2, fmt.Sprintf("OVH CRITICAL - dedicated %s state=%s | time=%.2fms", out.Name, out.State, elapsedMs)
		default:
			return 1, fmt.Sprintf("OVH WARNING - dedicated %s state=%s | time=%.2fms", out.Name, out.State, elapsedMs)
		}

	case "vps":
		if strings.TrimSpace(*vps) == "" {
			return 3, "UNKNOWN - check_ovh --mode vps requires --vps"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/vps/%s", url.PathEscape(*vps)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - vps %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - vps HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name  string `json:"name"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid vps JSON: %v", err)
		}
		switch strings.ToLower(out.State) {
		case "running":
			return 0, fmt.Sprintf("OVH OK - vps %s running | time=%.2fms", out.Name, elapsedMs)
		case "installing", "rebooting", "upgrading", "rescue":
			return 1, fmt.Sprintf("OVH WARNING - vps %s state=%s | time=%.2fms", out.Name, out.State, elapsedMs)
		default:
			return 2, fmt.Sprintf("OVH CRITICAL - vps %s state=%s | time=%.2fms", out.Name, out.State, elapsedMs)
		}

	case "domain":
		if strings.TrimSpace(*domain) == "" {
			return 3, "UNKNOWN - check_ovh --mode domain requires --domain"
		}
		code, body, elapsedMs, err := ovhGet(fmt.Sprintf("/domain/%s/serviceInfos", url.PathEscape(*domain)))
		if err != nil {
			return 2, fmt.Sprintf("OVH CRITICAL - domain %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("OVH CRITICAL - domain HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Status     string `json:"status"`
			Expiration string `json:"expiration"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh invalid domain JSON: %v", err)
		}
		warnDays := 30.0
		critDays := 7.0
		if strings.TrimSpace(*warnRaw) != "" {
			v, pErr := strconv.ParseFloat(strings.TrimSpace(*warnRaw), 64)
			if pErr != nil {
				return 3, fmt.Sprintf("UNKNOWN - check_ovh -w: %v", pErr)
			}
			warnDays = v
		}
		if strings.TrimSpace(*critRaw) != "" {
			v, pErr := strconv.ParseFloat(strings.TrimSpace(*critRaw), 64)
			if pErr != nil {
				return 3, fmt.Sprintf("UNKNOWN - check_ovh -c: %v", pErr)
			}
			critDays = v
		}
		expTime, tErr := time.Parse("2006-01-02", strings.TrimSpace(out.Expiration))
		if tErr != nil {
			expTime, tErr = time.Parse(time.RFC3339, strings.TrimSpace(out.Expiration))
		}
		if tErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_ovh domain %s unparseable expiration %q", *domain, out.Expiration)
		}
		daysLeft := expTime.Sub(env.clockOrReal().Now().UTC()).Hours() / 24.0
		perf := fmt.Sprintf("days_left=%.1f;%.0f;%.0f;0 time=%.2fms", daysLeft, warnDays, critDays, elapsedMs)
		if !strings.EqualFold(out.Status, "ok") {
			return 2, fmt.Sprintf("OVH CRITICAL - domain %s status=%s expires=%s | %s", *domain, out.Status, out.Expiration, perf)
		}
		if daysLeft <= critDays {
			return 2, fmt.Sprintf("OVH CRITICAL - domain %s expires in %.1f days (%s) | %s", *domain, daysLeft, out.Expiration, perf)
		}
		if daysLeft <= warnDays {
			return 1, fmt.Sprintf("OVH WARNING - domain %s expires in %.1f days (%s) | %s", *domain, daysLeft, out.Expiration, perf)
		}
		return 0, fmt.Sprintf("OVH OK - domain %s valid for %.1f days (%s) | %s", *domain, daysLeft, out.Expiration, perf)

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_ovh unsupported mode %q", *mode)
	}
}
