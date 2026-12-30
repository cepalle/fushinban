// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	cloudflareStatusURL = "https://www.cloudflarestatus.com/api/v2/summary.json"
	cloudflareAPIURL    = "https://api.cloudflare.com/client/v4"
	// The other groups of the status page list more than 300 data centers. Some of them are always in
	// maintenance or rerouted, without any effect on the service.
	cloudflareServicesGroup = "Cloudflare Sites and Services"
)

var cloudflareZoneStates = map[string]int{"active": 0, "pending": 1, "initializing": 1, "moved": 1}

func checkCloudflare(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_cloudflare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|api|token|zone|pool")
	tokenFlag := fs.String("api-token", "", "Cloudflare API token (env CLOUDFLARE_API_TOKEN)")
	zoneID := fs.String("zone-id", "", "Cloudflare Zone ID")
	accountID := fs.String("account-id", "", "Cloudflare Account ID (with --mode token: checks a token owned by the account)")
	poolID := fs.String("pool-id", "", "Cloudflare Load Balancer Pool ID")
	component := fs.String("component", "", "component filter for --mode status")
	endpoint := fs.String("endpoint", "", "custom API/status base URL (for tests)")
	warnRaw := fs.String("w", "", "warning API latency in seconds (api, token, zone, pool)")
	critRaw := fs.String("c", "", "critical API latency in seconds (api, token, zone, pool)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_cloudflare args: %v", err)
	}

	api := cloudAPI{env: env, label: "CLOUDFLARE", insecure: *insecure}
	custom := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	base := cmp.Or(custom, cloudflareAPIURL)
	m := strings.ToLower(strings.TrimSpace(*mode))
	switch m {
	case "status":
		scope := statuspageScope{component: *component, mainGroup: cloudflareServicesGroup}
		return evalStatuspageV2(ctx, env, *insecure, cmp.Or(custom, cloudflareStatusURL), scope, "CLOUDFLARE")
	case "api":
		return api.reachable(ctx, base+"/ips", *warnRaw, *critRaw)
	}

	apiToken, fromEnv := envFallbackWithSource(*tokenFlag, "CLOUDFLARE_API_TOKEN")
	if apiToken == "" {
		return 3, "UNKNOWN - check_cloudflare requires --api-token or CLOUDFLARE_API_TOKEN"
	}
	if fromEnv && custom != "" && !strings.EqualFold(custom, cloudflareAPIURL) {
		return 3, "UNKNOWN - check_cloudflare refuses custom --endpoint when using ambient environment credentials"
	}
	hdrs := map[string]string{"Authorization": "Bearer " + apiToken, "Accept": "application/json"}
	api.headers = func(string) map[string]string { return hdrs }

	// answer adds the latency thresholds to the state of the resource.
	answer := func(sev int, elapsedMs float64, extraPerf, format string, a ...any) (int, string) {
		rc, perf, note, err := evalLatency(elapsedMs, *warnRaw, *critRaw)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_cloudflare %v", err)
		}
		if rc <= sev {
			rc, note = sev, ""
		}
		return probeResultf(rc, extraPerf+perf, "CLOUDFLARE %s - %s in %.1fms%s", severityWord(rc), fmt.Sprintf(format, a...), elapsedMs, note)
	}

	switch m {
	case "token":
		path := "/user/tokens/verify"
		if acc := strings.TrimSpace(*accountID); acc != "" {
			path = "/accounts/" + url.PathEscape(acc) + "/tokens/verify"
		}
		status, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, base+path, hdrs, nil)
		if err != nil {
			return probeResultf(2, "", "CLOUDFLARE CRITICAL - token %v", err)
		}
		if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
			fail := api.failure("token", status, shortHTTPBodyMsg(body), elapsedMs)
			return fail.code, fail.output
		}
		var out struct {
			Success bool `json:"success"`
			Result  struct {
				Status string `json:"status"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return probeResultf(3, timePerf(elapsedMs), "CLOUDFLARE UNKNOWN - token invalid JSON (HTTP %d): %v", status, err)
		}
		// An unknown token is an HTTP 400 answer.
		if status != http.StatusOK || !out.Success || !strings.EqualFold(out.Result.Status, "active") {
			return answer(2, elapsedMs, "", "token refused (HTTP %d, status=%s)", status, cmp.Or(out.Result.Status, "invalid"))
		}
		return answer(0, elapsedMs, "", "token active")

	case "zone":
		if strings.TrimSpace(*zoneID) == "" {
			return 3, "UNKNOWN - check_cloudflare --mode zone requires --zone-id"
		}
		var out struct {
			Result struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"result"`
		}
		elapsedMs, fail := api.getJSON(ctx, "zone", base+"/zones/"+url.PathEscape(*zoneID), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		return answer(stateSeverity(cloudflareZoneStates, out.Result.Status), elapsedMs, "", "zone %s status=%s", out.Result.Name, out.Result.Status)

	case "pool":
		if strings.TrimSpace(*accountID) == "" || strings.TrimSpace(*poolID) == "" {
			return 3, "UNKNOWN - check_cloudflare --mode pool requires --account-id and --pool-id"
		}
		var out struct {
			Result struct {
				PopHealth map[string]struct {
					Healthy bool `json:"healthy"`
				} `json:"pop_health"`
			} `json:"result"`
		}
		elapsedMs, fail := api.getJSON(ctx, "pool", fmt.Sprintf("%s/accounts/%s/load_balancers/pools/%s/health", base, url.PathEscape(*accountID), url.PathEscape(*poolID)), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		total := len(out.Result.PopHealth)
		healthy := 0
		for _, pop := range out.Result.PopHealth {
			if pop.Healthy {
				healthy++
			}
		}
		perf := fmt.Sprintf("healthy_pops=%d total_pops=%d ", healthy, total)
		if total == 0 {
			return answer(3, elapsedMs, perf, "pool %s has no health data (is a monitor attached to it?)", *poolID)
		}
		sev := 0
		switch {
		case healthy == 0:
			sev = 2
		case healthy < total:
			sev = 1
		}
		return answer(sev, elapsedMs, perf, "pool %s healthy from %d of %d data centers", *poolID, healthy, total)

	default:
		return probeResultf(3, "", "UNKNOWN - check_cloudflare unsupported mode %q (status|api|token|zone|pool)", *mode)
	}
}
