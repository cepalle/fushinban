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

const scalewayStatusURL = "https://status.scaleway.com/api/v2/summary.json"

func checkScaleway(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_scaleway", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|instance|rdb|kapsule")
	secretKeyFlag := fs.String("secret-key", "", "Scaleway secret key (env SCW_SECRET_KEY)")
	zone := fs.String("zone", "fr-par-1", "Scaleway zone")
	region := fs.String("region", "fr-par", "Scaleway region")
	instanceID := fs.String("instance-id", "", "Instance or RDB instance ID")
	clusterID := fs.String("cluster-id", "", "Kapsule cluster ID")
	component := fs.String("component", "", "component filter for --mode status")
	endpoint := fs.String("endpoint", "", "custom API/status base URL (for tests)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_scaleway args: %v", err)
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	if m == "status" {
		target := scalewayStatusURL
		if ep := strings.TrimSpace(*endpoint); ep != "" {
			target = ep
		}
		return evalStatuspageV2(ctx, env, *insecure, target, *component, "SCALEWAY")
	}

	secretKey := envFallback(*secretKeyFlag, "SCW_SECRET_KEY")
	if secretKey == "" {
		return 3, "UNKNOWN - check_scaleway requires --secret-key or SCW_SECRET_KEY"
	}
	base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	if base == "" {
		base = "https://api.scaleway.com"
	}
	hdrs := map[string]string{
		"X-Auth-Token": secretKey,
		"Accept":       "application/json",
	}

	switch m {
	case "instance":
		if strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_scaleway --mode instance requires --instance-id"
		}
		u := fmt.Sprintf("%s/instance/v1/zones/%s/servers/%s", base, url.PathEscape(*zone), url.PathEscape(*instanceID))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - instance %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - instance HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Server struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"server"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_scaleway invalid instance JSON: %v", err)
		}
		switch strings.ToLower(out.Server.State) {
		case "running":
			return 0, fmt.Sprintf("SCALEWAY OK - instance %s running | time=%.2fms", out.Server.Name, elapsedMs)
		case "starting", "stopping", "stopped in place":
			return 1, fmt.Sprintf("SCALEWAY WARNING - instance %s state=%s | time=%.2fms", out.Server.Name, out.Server.State, elapsedMs)
		default:
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - instance %s state=%s | time=%.2fms", out.Server.Name, out.Server.State, elapsedMs)
		}

	case "rdb":
		if strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_scaleway --mode rdb requires --instance-id"
		}
		u := fmt.Sprintf("%s/rdb/v1/regions/%s/instances/%s", base, url.PathEscape(*region), url.PathEscape(*instanceID))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - rdb %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - rdb HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_scaleway invalid rdb JSON: %v", err)
		}
		switch strings.ToLower(out.Status) {
		case "ready":
			return 0, fmt.Sprintf("SCALEWAY OK - rdb %s ready | time=%.2fms", out.Name, elapsedMs)
		case "provisioning", "configuring", "restarting", "backuping", "autohealing", "initializing":
			return 1, fmt.Sprintf("SCALEWAY WARNING - rdb %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - rdb %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		}

	case "kapsule":
		if strings.TrimSpace(*clusterID) == "" {
			return 3, "UNKNOWN - check_scaleway --mode kapsule requires --cluster-id"
		}
		u := fmt.Sprintf("%s/k8s/v1/regions/%s/clusters/%s", base, url.PathEscape(*region), url.PathEscape(*clusterID))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - kapsule %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - kapsule HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_scaleway invalid kapsule JSON: %v", err)
		}
		switch strings.ToLower(out.Status) {
		case "ready":
			return 0, fmt.Sprintf("SCALEWAY OK - kapsule %s ready | time=%.2fms", out.Name, elapsedMs)
		case "creating", "updating", "pool_required", "locked":
			return 1, fmt.Sprintf("SCALEWAY WARNING - kapsule %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("SCALEWAY CRITICAL - kapsule %s status=%s | time=%.2fms", out.Name, out.Status, elapsedMs)
		}

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_scaleway unsupported mode %q (status|instance|rdb|kapsule)", *mode)
	}
}
