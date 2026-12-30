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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	azureDefaultEndpoint     = "https://management.azure.com"
	azureDefaultAuthEndpoint = "https://login.microsoftonline.com"
)

func resolveAzureBearerToken(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	directTok, authBase, tenantID, clientID, clientSecret string,
	customEndpoint, customAuthEndpoint bool,
) (string, error) {
	if tok := strings.TrimSpace(directTok); tok != "" {
		return tok, nil
	}

	var (
		tenant, cid, csec string
		fromEnv           bool
	)
	hasExplicitSP := strings.TrimSpace(tenantID) != "" || strings.TrimSpace(clientID) != "" || strings.TrimSpace(clientSecret) != ""
	if !hasExplicitSP {
		if tok, tokFromEnv := envFallbackWithSource("", "AZURE_ACCESS_TOKEN"); tok != "" {
			if tokFromEnv && (customEndpoint || customAuthEndpoint) {
				return "", fmt.Errorf("custom --endpoint/--auth-endpoint forbidden when using ambient environment credentials")
			}
			return tok, nil
		}
	}

	var tEnv, cEnv, sEnv bool
	tenant, tEnv = envFallbackWithSource(tenantID, "AZURE_TENANT_ID")
	cid, cEnv = envFallbackWithSource(clientID, "AZURE_CLIENT_ID")
	csec, sEnv = envFallbackWithSource(clientSecret, "AZURE_CLIENT_SECRET")
	fromEnv = tEnv || cEnv || sEnv
	if tenant == "" || cid == "" || csec == "" {
		return "", fmt.Errorf("requires --access-token or --tenant-id/--client-id/--client-secret")
	}
	if fromEnv && (customEndpoint || customAuthEndpoint) {
		return "", fmt.Errorf("custom --endpoint/--auth-endpoint forbidden when using ambient environment credentials")
	}

	cache := env.cloudCacheOrInit()
	now := env.clockOrReal().Now().UTC()
	tokURL := fmt.Sprintf("%s/%s/oauth2/v2.0/token", strings.TrimRight(authBase, "/"), url.PathEscape(tenant))
	cacheKey := tokenCacheKey("azure", tokURL, cid, csec)
	if cached, ok := cache.azureTokens.get(cacheKey, now); ok {
		return cached, nil
	}

	sfKey := cacheKey + ":" + strconv.FormatBool(insecure)
	return singleflightString(ctx, &cache.tokenSF, sfKey, func(sfCtx context.Context) (string, error) {
		reqNow := env.clockOrReal().Now().UTC()
		if cached, ok := cache.azureTokens.get(cacheKey, reqNow); ok {
			return cached, nil
		}
		form := url.Values{
			"grant_type":    {"client_credentials"},
			"client_id":     {cid},
			"client_secret": {csec},
			"scope":         {"https://management.azure.com/.default"},
		}.Encode()
		code, _, body, _, err := doCloudRequest(sfCtx, env, insecure, http.MethodPost, tokURL, map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Accept":       "application/json",
		}, []byte(form))
		if err != nil {
			return "", fmt.Errorf("token exchange: %w", err)
		}
		if code != http.StatusOK {
			return "", fmt.Errorf("token endpoint HTTP %d: %s", code, shortHTTPBodyMsg(body))
		}
		var resp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
		}
		if err := json.Unmarshal(body, &resp); err != nil || resp.AccessToken == "" {
			return "", fmt.Errorf("token response missing access_token")
		}
		if resp.ExpiresIn <= 0 {
			resp.ExpiresIn = 3600
		}
		cache.azureTokens.set(cacheKey, resp.AccessToken, reqNow.Add(time.Duration(resp.ExpiresIn)*time.Second), reqNow)
		return resp.AccessToken, nil
	})
}

var (
	azureHealthStates = map[string]int{"available": 0, "degraded": 1, "unknown": 1}
	azurePowerStates  = map[string]int{"running": 0, "starting": 1, "stopping": 1, "deallocating": 1}
	azureDurationRe   = regexp.MustCompile(`^P(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)
)

// azureTimespan turns a duration such as PT15M into the start/end pair that Azure Monitor expects.
func azureTimespan(raw string, now time.Time) (string, error) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if strings.Contains(s, "/") {
		return s, nil
	}
	var d time.Duration
	if parts := azureDurationRe.FindStringSubmatch(s); parts != nil {
		for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
			if parts[i+1] == "" {
				continue
			}
			n, err := strconv.Atoi(parts[i+1])
			if err != nil {
				return "", fmt.Errorf("invalid --timespan %q: %w", raw, err)
			}
			d += time.Duration(n) * unit
		}
	}
	if d <= 0 {
		return "", fmt.Errorf("invalid --timespan %q (expected a duration such as PT15M, or start/end)", raw)
	}
	return now.Add(-d).Format(time.RFC3339) + "/" + now.Format(time.RFC3339), nil
}

func checkAzure(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_azure", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "resource-health", "api|resource-health|vm|monitor|aks")
	tenantID := fs.String("tenant-id", "", "Entra ID tenant ID (env AZURE_TENANT_ID)")
	clientID := fs.String("client-id", "", "Entra ID client ID (env AZURE_CLIENT_ID)")
	clientSecret := fs.String("client-secret", "", "Entra ID client secret (env AZURE_CLIENT_SECRET)")
	subFlag := fs.String("subscription-id", "", "Azure subscription ID (env AZURE_SUBSCRIPTION_ID)")
	accessToken := fs.String("access-token", "", "OAuth2 bearer token (env AZURE_ACCESS_TOKEN)")
	resourceGroup := fs.String("resource-group", "", "Azure resource group")
	resourceID := fs.String("resource-id", "", "full Azure resource ID")
	vm := fs.String("vm", "", "Virtual Machine name")
	cluster := fs.String("cluster", "", "AKS cluster name")
	metric := fs.String("metric", "", "Azure Monitor metric name")
	aggregation := fs.String("aggregation", "Average", "Azure Monitor aggregation (Average|Maximum|Minimum|Total|Count)")
	timespan := fs.String("timespan", "PT15M", "Azure Monitor period: ISO 8601 duration, or start/end")
	endpoint := fs.String("endpoint", azureDefaultEndpoint, "ARM API base URL")
	authEndpoint := fs.String("auth-endpoint", azureDefaultAuthEndpoint, "Entra ID base URL")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_azure args: %v", err)
	}

	api := cloudAPI{env: env, label: "AZURE", insecure: *insecure}
	base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	authBase := strings.TrimRight(strings.TrimSpace(*authEndpoint), "/")
	m := strings.ToLower(strings.TrimSpace(*mode))
	if m == "api" {
		return api.reachable(ctx, base+"/metadata/endpoints?api-version=2022-09-01", "", "")
	}

	customEndpoint := !strings.EqualFold(base, azureDefaultEndpoint)
	customAuthEndpoint := !strings.EqualFold(authBase, azureDefaultAuthEndpoint)
	token, err := resolveAzureBearerToken(ctx, env, *insecure, *accessToken, authBase, *tenantID, *clientID, *clientSecret, customEndpoint, customAuthEndpoint)
	if err != nil {
		if isCloudTransportErr(err) {
			return probeResultf(2, "", "AZURE CRITICAL - auth %v", err)
		}
		return probeResultf(3, "", "UNKNOWN - check_azure auth: %v", err)
	}
	sub := envFallback(*subFlag, "AZURE_SUBSCRIPTION_ID")
	hdrs := map[string]string{"Authorization": "Bearer " + token, "Accept": "application/json"}
	api.headers = func(string) map[string]string { return hdrs }
	rid := strings.TrimPrefix(strings.TrimSpace(*resourceID), "/")

	switch m {
	case "resource-health":
		if rid == "" {
			return 3, "UNKNOWN - check_azure --mode resource-health requires --resource-id"
		}
		var out struct {
			Properties struct {
				AvailabilityState string `json:"availabilityState"`
				Summary           string `json:"summary"`
			} `json:"properties"`
		}
		elapsedMs, fail := api.getJSON(ctx, "resource-health", fmt.Sprintf("%s/%s/providers/Microsoft.ResourceHealth/availabilityStatuses/current?api-version=2022-10-01", base, rid), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		sev := stateSeverity(azureHealthStates, out.Properties.AvailabilityState)
		return probeResultf(sev, timePerf(elapsedMs), "AZURE %s - %s (%s)", severityWord(sev), out.Properties.AvailabilityState, truncateSnippet(out.Properties.Summary, 80))

	case "vm":
		if sub == "" || strings.TrimSpace(*resourceGroup) == "" || strings.TrimSpace(*vm) == "" {
			return 3, "UNKNOWN - check_azure --mode vm requires --subscription-id, --resource-group, and --vm"
		}
		var out struct {
			Statuses []struct {
				Code string `json:"code"`
			} `json:"statuses"`
		}
		elapsedMs, fail := api.getJSON(ctx, "VM", fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s/instanceView?api-version=2023-07-01",
			base, url.PathEscape(sub), url.PathEscape(*resourceGroup), url.PathEscape(*vm)), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		power := "unknown"
		for _, st := range out.Statuses {
			if p, ok := strings.CutPrefix(st.Code, "PowerState/"); ok {
				power = p
				break
			}
		}
		sev := stateSeverity(azurePowerStates, power)
		return probeResultf(sev, timePerf(elapsedMs), "AZURE %s - VM %s power=%s", severityWord(sev), *vm, power)

	case "monitor":
		metricName := strings.TrimSpace(*metric)
		if rid == "" || metricName == "" {
			return 3, "UNKNOWN - check_azure --mode monitor requires --resource-id and --metric"
		}
		period, err := azureTimespan(*timespan, env.clockOrReal().Now().UTC())
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_azure %v", err)
		}
		q := url.Values{
			"api-version": {"2023-10-01"},
			"metricnames": {metricName},
			"timespan":    {period},
			"aggregation": {strings.TrimSpace(*aggregation)},
		}
		// Only the requested aggregation is present in each point.
		var out struct {
			Value []struct {
				Timeseries []struct {
					Data []map[string]any `json:"data"`
				} `json:"timeseries"`
			} `json:"value"`
		}
		elapsedMs, fail := api.getJSON(ctx, "monitor", fmt.Sprintf("%s/%s/providers/Microsoft.Insights/metrics?%s", base, rid, q.Encode()), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		var val float64
		found := false
		if len(out.Value) > 0 && len(out.Value[0].Timeseries) > 0 {
			key := strings.ToLower(strings.TrimSpace(*aggregation))
			for _, point := range slices.Backward(out.Value[0].Timeseries[0].Data) {
				if val, found = point[key].(float64); found {
					break
				}
			}
		}
		if !found {
			return probeResultf(3, timePerf(elapsedMs), "AZURE UNKNOWN - %s returned no point", metricName)
		}
		rc, wp, cp, wl, cl, err := evalNumericRanges(val, *warnRaw, *critRaw)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_azure %v", err)
		}
		perf := fmt.Sprintf("%s=%s;%s;%s %s", sanitizeMetricLabel(metricName), formatNumber(val), wp, cp, timePerf(elapsedMs))
		return probeResultf(rc, perf, "AZURE %s - %s=%.2f%s", severityWord(rc), metricName, val, thresholdNote(rc, wl, cl))

	case "aks":
		if sub == "" || strings.TrimSpace(*resourceGroup) == "" || strings.TrimSpace(*cluster) == "" {
			return 3, "UNKNOWN - check_azure --mode aks requires --subscription-id, --resource-group, and --cluster"
		}
		var out struct {
			Properties struct {
				ProvisioningState string `json:"provisioningState"`
				PowerState        struct {
					Code string `json:"code"`
				} `json:"powerState"`
			} `json:"properties"`
		}
		elapsedMs, fail := api.getJSON(ctx, "AKS", fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.ContainerService/managedClusters/%s?api-version=2023-10-01",
			base, url.PathEscape(sub), url.PathEscape(*resourceGroup), url.PathEscape(*cluster)), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		power, prov := out.Properties.PowerState.Code, out.Properties.ProvisioningState
		sev := 2
		switch {
		case strings.EqualFold(power, "Running") && strings.EqualFold(prov, "Succeeded"):
			sev = 0
		case strings.EqualFold(power, "Running"), strings.EqualFold(prov, "Updating"), strings.EqualFold(prov, "Creating"):
			sev = 1
		}
		return probeResultf(sev, timePerf(elapsedMs), "AZURE %s - AKS %s power=%s provisioning=%s", severityWord(sev), *cluster, power, prov)

	default:
		return probeResultf(3, "", "UNKNOWN - check_azure unsupported mode %q (api|resource-health|vm|monitor|aks)", *mode)
	}
}
