// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const cloudflareStatusURL = "https://www.cloudflarestatus.com/api/v2/summary.json"

func checkCloudflare(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_cloudflare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|token|zone|pool")
	tokenFlag := fs.String("api-token", "", "Cloudflare API token (env CLOUDFLARE_API_TOKEN)")
	zoneID := fs.String("zone-id", "", "Cloudflare Zone ID")
	accountID := fs.String("account-id", "", "Cloudflare Account ID")
	poolID := fs.String("pool-id", "", "Cloudflare Load Balancer Pool ID")
	component := fs.String("component", "", "component filter for --mode status")
	endpoint := fs.String("endpoint", "", "custom API/status base URL (for tests)")
	warnRaw := fs.String("w", "", "warning latency threshold in seconds")
	critRaw := fs.String("c", "", "critical latency threshold in seconds")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_cloudflare args: %v", err)
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	if m == "status" {
		target := cloudflareStatusURL
		if ep := strings.TrimSpace(*endpoint); ep != "" {
			target = ep
		}
		return evalStatuspageV2(ctx, env, *insecure, target, *component, "CLOUDFLARE")
	}

	apiToken := envFallback(*tokenFlag, "CLOUDFLARE_API_TOKEN")
	if apiToken == "" {
		return 3, "UNKNOWN - check_cloudflare requires --api-token or CLOUDFLARE_API_TOKEN"
	}
	base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	hdrs := map[string]string{
		"Authorization": "Bearer " + apiToken,
		"Accept":        "application/json",
	}

	checkLatency := func(elapsedMs float64) (int, string, string, string, string, error) {
		return evalNumericRanges(elapsedMs/1000.0, *warnRaw, *critRaw)
	}

	switch m {
	case "token":
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, base+"/user/tokens/verify", hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - token %v", err)
		}
		var out struct {
			Success bool `json:"success"`
			Result  struct {
				Status string `json:"status"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_cloudflare invalid token JSON: %v", err)
		}
		rc, wp, cp, _, _, rErr := checkLatency(elapsedMs)
		if rErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_cloudflare %v", rErr)
		}
		perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, wp, cp)
		if code != http.StatusOK || !out.Success || !strings.EqualFold(out.Result.Status, "active") {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - token invalid (HTTP %d, status=%s) | %s", code, out.Result.Status, perf)
		}
		return rc, fmt.Sprintf("CLOUDFLARE %s - token active (%.1fms) | %s", severityWord(rc), elapsedMs, perf)

	case "zone":
		if strings.TrimSpace(*zoneID) == "" {
			return 3, "UNKNOWN - check_cloudflare --mode zone requires --zone-id"
		}
		u := fmt.Sprintf("%s/zones/%s", base, url.PathEscape(*zoneID))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - zone %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - zone HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Success bool `json:"success"`
			Result  struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_cloudflare invalid zone JSON: %v", err)
		}
		rc, wp, cp, _, _, rErr := checkLatency(elapsedMs)
		if rErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_cloudflare %v", rErr)
		}
		perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, wp, cp)
		if !out.Success {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - zone %s API error | %s", *zoneID, perf)
		}
		switch strings.ToLower(out.Result.Status) {
		case "active":
			return rc, fmt.Sprintf("CLOUDFLARE %s - zone %s active | %s", severityWord(rc), out.Result.Name, perf)
		case "pending", "initializing", "moved":
			return max(rc, 1), fmt.Sprintf("CLOUDFLARE WARNING - zone %s status=%s | %s", out.Result.Name, out.Result.Status, perf)
		default:
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - zone %s status=%s | %s", out.Result.Name, out.Result.Status, perf)
		}

	case "pool":
		if strings.TrimSpace(*accountID) == "" || strings.TrimSpace(*poolID) == "" {
			return 3, "UNKNOWN - check_cloudflare --mode pool requires --account-id and --pool-id"
		}
		u := fmt.Sprintf("%s/accounts/%s/load_balancers/pools/%s/health", base, url.PathEscape(*accountID), url.PathEscape(*poolID))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - pool %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - pool HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Success bool `json:"success"`
			Result  struct {
				PopHealth map[string]struct {
					Healthy bool `json:"healthy"`
				} `json:"pop_health"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_cloudflare invalid pool JSON: %v", err)
		}
		total := len(out.Result.PopHealth)
		healthy := 0
		for _, pop := range out.Result.PopHealth {
			if pop.Healthy {
				healthy++
			}
		}
		perf := fmt.Sprintf("healthy_pops=%d total_pops=%d time=%.2fms", healthy, total, elapsedMs)
		if !out.Success || total == 0 || healthy == 0 {
			return 2, fmt.Sprintf("CLOUDFLARE CRITICAL - pool %s %d/%d PoPs healthy | %s", *poolID, healthy, total, perf)
		}
		if healthy < total {
			return 1, fmt.Sprintf("CLOUDFLARE WARNING - pool %s %d/%d PoPs healthy | %s", *poolID, healthy, total, perf)
		}
		return 0, fmt.Sprintf("CLOUDFLARE OK - pool %s %d/%d PoPs healthy | %s", *poolID, healthy, total, perf)

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_cloudflare unsupported mode %q (status|token|zone|pool)", *mode)
	}
}
