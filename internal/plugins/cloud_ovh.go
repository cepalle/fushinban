// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"cmp"
	"context"
	"crypto/sha1" // #nosec G505 -- OVHcloud API v1 protocol requires SHA-1 request signature
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

var ovhStatusPages = []string{"public-cloud", "bare-metal-servers", "hosted-private-cloud", "web-cloud", "network", "customer-service"}

// States published by the OVHcloud API schemas (https://eu.api.ovh.com/1.0/). A state missing from
// a table is CRITICAL. Snapshots and backups leave the resource available, hence OK.
var (
	ovhInstanceStates = map[string]int{
		"active": 0, "snapshotting": 0,
		"build": 1, "building": 1, "rebuild": 1, "reboot": 1, "hard_reboot": 1, "migrating": 1, "password": 1,
		"resize": 1, "resized": 1, "verify_resize": 1, "revert_resize": 1, "resuming": 1,
		"rescue": 1, "rescued": 1, "rescuing": 1, "unrescuing": 1, "unshelving": 1,
		"unknown": 3,
	}
	ovhDatabaseStates = map[string]int{
		"ready":    0,
		"creating": 1, "updating": 1, "pending": 1, "locked": 1, "locked_pending": 1, "locked_updating": 1, "to_drain": 1,
	}
	ovhKubeStates = map[string]int{
		"ready":      0,
		"installing": 1, "updating": 1, "redeploying": 1, "resetting": 1, "reopening": 1, "maintenance": 1,
		"unknown": 3,
	}
	ovhVPSStates = map[string]int{
		"running": 0, "backuping": 0,
		"installing": 1, "rebooting": 1, "upgrading": 1, "maintenance": 1, "rescued": 1, "stopping": 1,
	}
	ovhDomainStates = map[string]int{"ok": 0, "autorenewinprogress": 0, "increation": 1}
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

func isCustomOVHEndpoint(raw string) bool {
	switch strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/")) {
	case "", "ovh-eu", "ovh-ca", "ovh-us",
		"https://eu.api.ovh.com/1.0",
		"https://ca.api.ovh.com/1.0",
		"https://api.us.ovhcloud.com/1.0":
		return false
	default:
		return true
	}
}

func ovhSignature(appSecret, consumerKey, method, fullURL, body string, tstamp int64) string {
	raw := fmt.Sprintf("%s+%s+%s+%s+%s+%d", appSecret, consumerKey, strings.ToUpper(method), fullURL, body, tstamp)
	sum := sha1.Sum([]byte(raw)) // #nosec G401 -- mandated by OVHcloud API v1 spec
	return "$1$" + hex.EncodeToString(sum[:])
}

func ovhTimestamp(ctx context.Context, env PluginEnv, insecure bool, baseURL string) int64 {
	cache := env.cloudCacheOrInit()
	now := env.clockOrReal().Now().UTC()
	if delta, ok := cache.ovhClocks.get(baseURL, now); ok {
		return now.Unix() + delta
	}

	sfKey := baseURL + ":" + strconv.FormatBool(insecure)
	ch := cache.ovhClockSF.DoChan(sfKey, func() (any, error) {
		reqNow := env.clockOrReal().Now().UTC()
		if delta, ok := cache.ovhClocks.get(baseURL, reqNow); ok {
			return reqNow.Unix() + delta, nil
		}
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cloudTokenRefreshTimeout)
		defer cancel()
		code, _, body, _, err := doCloudRequest(sfCtx, env, insecure, http.MethodGet, baseURL+"/auth/time", map[string]string{
			"Accept": "application/json",
		}, nil)
		if err != nil || code != http.StatusOK {
			return reqNow.Unix(), nil
		}
		serverUnix, pErr := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
		if pErr != nil {
			return reqNow.Unix(), nil
		}
		delta := serverUnix - reqNow.Unix()
		cache.ovhClocks.set(baseURL, delta, reqNow.Add(ovhClockCacheTTL))
		return serverUnix, nil
	})
	select {
	case res := <-ch:
		if ts, ok := res.Val.(int64); ok {
			return ts
		}
		return now.Unix()
	case <-ctx.Done():
		return now.Unix()
	}
}

func ovhStatusURL(page string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(page))
	if !slices.Contains(ovhStatusPages, p) {
		return "", fmt.Errorf("unsupported --page %q (%s)", page, strings.Join(ovhStatusPages, "|"))
	}
	return "https://" + p + ".status-ovhcloud.com/api/v2/summary.json", nil
}

func checkOVH(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_ovh", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|api|me|instance|dbaas|kube|dedicated|vps|domain")
	endpointFlag := fs.String("endpoint", "ovh-eu", "ovh-eu|ovh-ca|ovh-us or custom base URL")
	page := fs.String("page", "public-cloud", "status page for --mode status ("+strings.Join(ovhStatusPages, "|")+")")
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
	warnRaw := fs.String("w", "30", "warning days before domain expiry")
	critRaw := fs.String("c", "7", "critical days before domain expiry")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_ovh args: %v", err)
	}

	api := cloudAPI{env: env, label: "OVH", insecure: *insecure}
	baseURL := resolveOVHEndpoint(*endpointFlag)
	m := strings.ToLower(strings.TrimSpace(*mode))
	switch m {
	case "status":
		target := strings.TrimSpace(*endpointFlag)
		if !hasHTTPPrefix(target) {
			var err error
			if target, err = ovhStatusURL(*page); err != nil {
				return probeResultf(3, "", "UNKNOWN - check_ovh %v", err)
			}
		}
		return evalStatuspageV2(ctx, env, *insecure, target, statuspageScope{component: *component}, "OVH")
	case "api":
		return api.reachable(ctx, baseURL+"/auth/time", "", "")
	}

	var (
		bearer, appKey, appSecret, consumerKey string
		fromEnv                                bool
	)
	if explicitBearer := strings.TrimSpace(*bearerFlag); explicitBearer != "" {
		bearer = explicitBearer
	} else {
		hasExplicitApp := strings.TrimSpace(*appKeyFlag) != "" || strings.TrimSpace(*appSecretFlag) != "" || strings.TrimSpace(*consumerKeyFlag) != ""
		if !hasExplicitApp {
			bearer, fromEnv = envFallbackWithSource("", "OVH_BEARER_TOKEN")
		}
		if bearer == "" {
			var akEnv, asEnv, ckEnv bool
			appKey, akEnv = envFallbackWithSource(*appKeyFlag, "OVH_APPLICATION_KEY")
			appSecret, asEnv = envFallbackWithSource(*appSecretFlag, "OVH_APPLICATION_SECRET")
			consumerKey, ckEnv = envFallbackWithSource(*consumerKeyFlag, "OVH_CONSUMER_KEY")
			fromEnv = akEnv || asEnv || ckEnv
		}
	}
	if bearer == "" && (appKey == "" || appSecret == "" || consumerKey == "") {
		return 3, "UNKNOWN - check_ovh requires --app-key/--app-secret/--consumer-key or --bearer-token (or the OVH_* environment variables)"
	}
	if fromEnv && isCustomOVHEndpoint(*endpointFlag) {
		return 3, "UNKNOWN - check_ovh refuses custom --endpoint when using ambient environment credentials"
	}
	api.identity = m == "me"
	api.headers = func(rawURL string) map[string]string {
		hdrs := map[string]string{"Accept": "application/json"}
		if bearer != "" {
			hdrs["Authorization"] = "Bearer " + bearer
			return hdrs
		}
		ts := ovhTimestamp(ctx, env, *insecure, baseURL)
		hdrs["X-Ovh-Application"] = appKey
		hdrs["X-Ovh-Consumer"] = consumerKey
		hdrs["X-Ovh-Timestamp"] = strconv.FormatInt(ts, 10)
		hdrs["X-Ovh-Signature"] = ovhSignature(appSecret, consumerKey, http.MethodGet, rawURL, "", ts)
		return hdrs
	}

	// Public Cloud resources share the same answer: a name, a region and a status.
	resource := func(what, apiPath string, states map[string]int) (int, string) {
		var out struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Status      string `json:"status"`
			State       string `json:"state"`
			Region      string `json:"region"`
		}
		elapsedMs, fail := api.getJSON(ctx, what, baseURL+apiPath, &out)
		if fail != nil {
			return fail.code, fail.output
		}
		name, state := cmp.Or(out.Name, out.Description, path.Base(apiPath)), cmp.Or(out.Status, out.State)
		sev := stateSeverity(states, state)
		text := fmt.Sprintf("%s %s status=%s", what, name, state)
		if out.Region != "" {
			text += fmt.Sprintf(" (%s)", out.Region)
		}
		return probeResultf(sev, timePerf(elapsedMs), "OVH %s - %s", severityWord(sev), text)
	}

	switch m {
	case "me":
		var out struct {
			Nichandle  string `json:"nichandle"`
			Subsidiary string `json:"ovhSubsidiary"`
		}
		elapsedMs, fail := api.getJSON(ctx, "/me", baseURL+"/me", &out)
		if fail != nil {
			return fail.code, fail.output
		}
		return probeResultf(0, timePerf(elapsedMs), "OVH OK - /me nichandle=%s subsidiary=%s (%.1fms)", out.Nichandle, out.Subsidiary, elapsedMs)

	case "instance":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_ovh --mode instance requires --project and --instance-id"
		}
		return resource("instance", fmt.Sprintf("/cloud/project/%s/instance/%s", url.PathEscape(*project), url.PathEscape(*instanceID)), ovhInstanceStates)

	case "dbaas":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*serviceID) == "" {
			return 3, "UNKNOWN - check_ovh --mode dbaas requires --project and --service-id"
		}
		return resource("dbaas", fmt.Sprintf("/cloud/project/%s/database/%s/%s",
			url.PathEscape(*project), url.PathEscape(*engine), url.PathEscape(*serviceID)), ovhDatabaseStates)

	case "kube":
		if strings.TrimSpace(*project) == "" || strings.TrimSpace(*clusterID) == "" {
			return 3, "UNKNOWN - check_ovh --mode kube requires --project and --cluster-id"
		}
		return resource("kube", fmt.Sprintf("/cloud/project/%s/kube/%s", url.PathEscape(*project), url.PathEscape(*clusterID)), ovhKubeStates)

	case "vps":
		if strings.TrimSpace(*vps) == "" {
			return 3, "UNKNOWN - check_ovh --mode vps requires --vps"
		}
		return resource("vps", "/vps/"+url.PathEscape(*vps), ovhVPSStates)

	case "dedicated":
		if strings.TrimSpace(*server) == "" {
			return 3, "UNKNOWN - check_ovh --mode dedicated requires --server"
		}
		var out struct {
			Name       string `json:"name"`
			State      string `json:"state"`
			PowerState string `json:"powerState"`
		}
		elapsedMs, fail := api.getJSON(ctx, "dedicated", baseURL+"/dedicated/server/"+url.PathEscape(*server), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		// The other states are error, hacked and hackedBlocked.
		sev := 0
		if !strings.EqualFold(out.State, "ok") || strings.EqualFold(out.PowerState, "poweroff") {
			sev = 2
		}
		text := fmt.Sprintf("dedicated %s state=%s", out.Name, out.State)
		if out.PowerState != "" {
			text += " power=" + out.PowerState
		}
		return probeResultf(sev, timePerf(elapsedMs), "OVH %s - %s", severityWord(sev), text)

	case "domain":
		if strings.TrimSpace(*domain) == "" {
			return 3, "UNKNOWN - check_ovh --mode domain requires --domain"
		}
		warnDays, err := strconv.ParseFloat(strings.TrimSpace(*warnRaw), 64)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_ovh -w expects a number of days: %v", err)
		}
		critDays, err := strconv.ParseFloat(strings.TrimSpace(*critRaw), 64)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_ovh -c expects a number of days: %v", err)
		}
		var out struct {
			Status     string `json:"status"`
			Expiration string `json:"expiration"`
		}
		elapsedMs, fail := api.getJSON(ctx, "domain", baseURL+"/domain/"+url.PathEscape(*domain)+"/serviceInfos", &out)
		if fail != nil {
			return fail.code, fail.output
		}
		expTime, err := time.Parse(time.DateOnly, strings.TrimSpace(out.Expiration))
		if err != nil {
			expTime, err = time.Parse(time.RFC3339, strings.TrimSpace(out.Expiration))
		}
		if err != nil {
			return probeResultf(3, timePerf(elapsedMs), "OVH UNKNOWN - domain %s unparseable expiration %q", *domain, out.Expiration)
		}
		daysLeft := expTime.Sub(env.clockOrReal().Now().UTC()).Hours() / 24.0
		perf := fmt.Sprintf("days_left=%.1f;%.0f;%.0f;0 %s", daysLeft, warnDays, critDays, timePerf(elapsedMs))
		sev := stateSeverity(ovhDomainStates, out.Status)
		switch {
		case daysLeft <= critDays:
			sev = 2
		case daysLeft <= warnDays:
			sev = max(sev, 1)
		}
		return probeResultf(sev, perf, "OVH %s - domain %s status=%s expires in %.1f days (%s)", severityWord(sev), *domain, out.Status, daysLeft, out.Expiration)

	default:
		return probeResultf(3, "", "UNKNOWN - check_ovh unsupported mode %q (status|api|me|instance|dbaas|kube|dedicated|vps|domain)", *mode)
	}
}
