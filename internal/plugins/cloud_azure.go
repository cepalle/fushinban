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
	"time"
)

var azureTokenCache = newOAuthTokenCache()

func resolveAzureBearerToken(ctx context.Context, env PluginEnv, insecure bool, directTok, authBase, tenantID, clientID, clientSecret string) (string, error) {
	if tok := envFallback(directTok, "AZURE_ACCESS_TOKEN"); tok != "" {
		return tok, nil
	}
	tenant := envFallback(tenantID, "AZURE_TENANT_ID")
	cid := envFallback(clientID, "AZURE_CLIENT_ID")
	csec := envFallback(clientSecret, "AZURE_CLIENT_SECRET")
	if tenant == "" || cid == "" || csec == "" {
		return "", fmt.Errorf("requires --access-token or --tenant-id/--client-id/--client-secret")
	}
	now := env.clockOrReal().Now().UTC()
	tokURL := fmt.Sprintf("%s/%s/oauth2/v2.0/token", strings.TrimRight(authBase, "/"), url.PathEscape(tenant))
	cacheKey := tokenCacheKey("azure", tokURL, cid, csec)
	if cached, ok := azureTokenCache.get(cacheKey, now); ok {
		return cached, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {cid},
		"client_secret": {csec},
		"scope":         {"https://management.azure.com/.default"},
	}.Encode()
	code, _, body, _, err := doCloudRequest(ctx, env, insecure, http.MethodPost, tokURL, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Accept":       "application/json",
	}, []byte(form))
	if err != nil {
		return "", fmt.Errorf("Azure token exchange: %w", err)
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("Azure token endpoint HTTP %d: %s", code, shortHTTPBodyMsg(body))
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.AccessToken == "" {
		return "", fmt.Errorf("Azure token response missing access_token")
	}
	if resp.ExpiresIn <= 0 {
		resp.ExpiresIn = 3600
	}
	azureTokenCache.set(cacheKey, resp.AccessToken, now.Add(time.Duration(resp.ExpiresIn)*time.Second), now)
	return resp.AccessToken, nil
}

func checkAzure(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_azure", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "resource-health", "resource-health|vm|monitor|aks")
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
	timespan := fs.String("timespan", "PT15M", "Azure Monitor ISO8601 duration")
	endpoint := fs.String("endpoint", "https://management.azure.com", "ARM API base URL")
	authEndpoint := fs.String("auth-endpoint", "https://login.microsoftonline.com", "Entra ID base URL")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_azure args: %v", err)
	}

	token, err := resolveAzureBearerToken(ctx, env, *insecure, *accessToken, *authEndpoint, *tenantID, *clientID, *clientSecret)
	if err != nil {
		if isCloudTransportErr(err) {
			return 2, fmt.Sprintf("AZURE CRITICAL - auth %v", err)
		}
		return 3, fmt.Sprintf("UNKNOWN - check_azure auth: %v", err)
	}
	base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	sub := envFallback(*subFlag, "AZURE_SUBSCRIPTION_ID")
	hdrs := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "resource-health":
		rid := strings.TrimPrefix(strings.TrimSpace(*resourceID), "/")
		if rid == "" {
			return 3, "UNKNOWN - check_azure --mode resource-health requires --resource-id"
		}
		u := fmt.Sprintf("%s/%s/providers/Microsoft.ResourceHealth/availabilityStatuses/current?api-version=2022-10-01", base, rid)
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("AZURE CRITICAL - resource-health %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AZURE CRITICAL - resource-health HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Properties struct {
				AvailabilityState string `json:"availabilityState"`
				Summary           string `json:"summary"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_azure invalid resource-health JSON: %v", err)
		}
		switch strings.ToLower(out.Properties.AvailabilityState) {
		case "available":
			return 0, fmt.Sprintf("AZURE OK - Available (%s) | time=%.2fms", truncateSnippet(out.Properties.Summary, 80), elapsedMs)
		case "degraded", "unknown":
			return 1, fmt.Sprintf("AZURE WARNING - %s (%s) | time=%.2fms", out.Properties.AvailabilityState, truncateSnippet(out.Properties.Summary, 80), elapsedMs)
		default:
			return 2, fmt.Sprintf("AZURE CRITICAL - %s (%s) | time=%.2fms", out.Properties.AvailabilityState, truncateSnippet(out.Properties.Summary, 80), elapsedMs)
		}

	case "vm":
		if sub == "" || strings.TrimSpace(*resourceGroup) == "" || strings.TrimSpace(*vm) == "" {
			return 3, "UNKNOWN - check_azure --mode vm requires --subscription-id, --resource-group, and --vm"
		}
		u := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Compute/virtualMachines/%s/instanceView?api-version=2023-07-01",
			base, url.PathEscape(sub), url.PathEscape(*resourceGroup), url.PathEscape(*vm))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("AZURE CRITICAL - VM %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AZURE CRITICAL - VM HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Statuses []struct {
				Code          string `json:"code"`
				DisplayStatus string `json:"displayStatus"`
			} `json:"statuses"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_azure invalid VM JSON: %v", err)
		}
		power := ""
		for _, st := range out.Statuses {
			if strings.HasPrefix(st.Code, "PowerState/") {
				power = strings.TrimPrefix(st.Code, "PowerState/")
				break
			}
		}
		if strings.EqualFold(power, "running") {
			return 0, fmt.Sprintf("AZURE OK - VM %s running | time=%.2fms", *vm, elapsedMs)
		}
		if strings.EqualFold(power, "starting") || strings.EqualFold(power, "stopping") {
			return 1, fmt.Sprintf("AZURE WARNING - VM %s power=%s | time=%.2fms", *vm, power, elapsedMs)
		}
		return 2, fmt.Sprintf("AZURE CRITICAL - VM %s power=%s | time=%.2fms", *vm, power, elapsedMs)

	case "monitor":
		rid := strings.TrimPrefix(strings.TrimSpace(*resourceID), "/")
		if rid == "" || strings.TrimSpace(*metric) == "" {
			return 3, "UNKNOWN - check_azure --mode monitor requires --resource-id and --metric"
		}
		q := url.Values{
			"api-version": {"2023-10-01"},
			"metricnames": {strings.TrimSpace(*metric)},
			"timespan":    {strings.TrimSpace(*timespan)},
			"aggregation": {strings.TrimSpace(*aggregation)},
		}
		u := fmt.Sprintf("%s/%s/providers/microsoft.insights/metrics?%s", base, rid, q.Encode())
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("AZURE CRITICAL - monitor %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AZURE CRITICAL - monitor HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Value []struct {
				Timeseries []struct {
					Data []struct {
						Average *float64 `json:"average"`
						Maximum *float64 `json:"maximum"`
						Minimum *float64 `json:"minimum"`
						Total   *float64 `json:"total"`
						Count   *float64 `json:"count"`
					} `json:"data"`
				} `json:"timeseries"`
			} `json:"value"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_azure invalid monitor JSON: %v", err)
		}
		var val *float64
		if len(out.Value) > 0 && len(out.Value[0].Timeseries) > 0 {
			data := out.Value[0].Timeseries[0].Data
			for i := len(data) - 1; i >= 0; i-- {
				d := data[i]
				switch strings.ToLower(strings.TrimSpace(*aggregation)) {
				case "maximum":
					val = d.Maximum
				case "minimum":
					val = d.Minimum
				case "total":
					val = d.Total
				case "count":
					val = d.Count
				default:
					val = d.Average
				}
				if val != nil {
					break
				}
			}
		}
		if val == nil {
			return 3, fmt.Sprintf("UNKNOWN - Azure Monitor %s returned no datapoints | time=%.2fms", *metric, elapsedMs)
		}
		rc, wp, cp, wl, cl, rErr := evalNumericRanges(*val, *warnRaw, *critRaw)
		if rErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_azure %v", rErr)
		}
		ml := sanitizeMetricLabel(*metric)
		perf := fmt.Sprintf("%s=%.2f;%s;%s time=%.2fms", ml, *val, wp, cp, elapsedMs)
		if rc == 2 {
			return 2, fmt.Sprintf("AZURE CRITICAL - %s=%.2f (threshold %s) | %s", *metric, *val, cl, perf)
		}
		if rc == 1 {
			return 1, fmt.Sprintf("AZURE WARNING - %s=%.2f (threshold %s) | %s", *metric, *val, wl, perf)
		}
		return 0, fmt.Sprintf("AZURE OK - %s=%.2f | %s", *metric, *val, perf)

	case "aks":
		if sub == "" || strings.TrimSpace(*resourceGroup) == "" || strings.TrimSpace(*cluster) == "" {
			return 3, "UNKNOWN - check_azure --mode aks requires --subscription-id, --resource-group, and --cluster"
		}
		u := fmt.Sprintf("%s/subscriptions/%s/resourceGroups/%s/providers/Microsoft.ContainerService/managedClusters/%s?api-version=2023-10-01",
			base, url.PathEscape(sub), url.PathEscape(*resourceGroup), url.PathEscape(*cluster))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("AZURE CRITICAL - AKS %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AZURE CRITICAL - AKS HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Properties struct {
				ProvisioningState string `json:"provisioningState"`
				PowerState        struct {
					Code string `json:"code"`
				} `json:"powerState"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_azure invalid AKS JSON: %v", err)
		}
		ps := out.Properties.PowerState.Code
		prov := out.Properties.ProvisioningState
		if strings.EqualFold(ps, "Running") && strings.EqualFold(prov, "Succeeded") {
			return 0, fmt.Sprintf("AZURE OK - AKS %s Running (provisioning=%s) | time=%.2fms", *cluster, prov, elapsedMs)
		}
		if strings.EqualFold(ps, "Running") || strings.EqualFold(prov, "Updating") || strings.EqualFold(prov, "Creating") {
			return 1, fmt.Sprintf("AZURE WARNING - AKS %s power=%s provisioning=%s | time=%.2fms", *cluster, ps, prov, elapsedMs)
		}
		return 2, fmt.Sprintf("AZURE CRITICAL - AKS %s power=%s provisioning=%s | time=%.2fms", *cluster, ps, prov, elapsedMs)

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_azure unsupported mode %q (resource-health|vm|monitor|aks)", *mode)
	}
}
