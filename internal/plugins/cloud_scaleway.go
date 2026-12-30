// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
)

const (
	scalewayStatusURL = "https://status.scaleway.com/api/v2/summary.json"
	scalewayAPIURL    = "https://api.scaleway.com"
)

// States published by the Scaleway API. A state missing from a table is CRITICAL. Snapshots and
// backups leave the database available, hence OK.
var (
	scalewayInstanceStates = map[string]int{"running": 0, "starting": 1, "stopping": 1}
	scalewayDatabaseStates = map[string]int{
		"ready": 0, "backuping": 0, "snapshotting": 0,
		"provisioning": 1, "configuring": 1, "restarting": 1, "autohealing": 1, "initializing": 1,
		"unknown": 3,
	}
	scalewayKapsuleStates = map[string]int{
		"ready":    0,
		"creating": 1, "updating": 1, "pool_required": 1, "locked": 1,
		"unknown": 3,
	}
)

func checkScaleway(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_scaleway", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|api|instance|rdb|kapsule")
	secretKeyFlag := fs.String("secret-key", "", "Scaleway secret key (env SCW_SECRET_KEY)")
	zone := fs.String("zone", "fr-par-1", "Scaleway zone")
	region := fs.String("region", "fr-par", "Scaleway region")
	instanceID := fs.String("instance-id", "", "Instance or RDB instance ID")
	clusterID := fs.String("cluster-id", "", "Kapsule cluster ID")
	component := fs.String("component", "", "component filter for --mode status")
	endpoint := fs.String("endpoint", "", "custom API/status base URL (for tests)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_scaleway args: %v", err)
	}

	api := cloudAPI{env: env, label: "SCALEWAY", insecure: *insecure}
	custom := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	base := cmp.Or(custom, scalewayAPIURL)
	m := strings.ToLower(strings.TrimSpace(*mode))
	switch m {
	case "status":
		return evalStatuspageV2(ctx, env, *insecure, cmp.Or(custom, scalewayStatusURL), statuspageScope{component: *component}, "SCALEWAY")
	case "api":
		return api.reachable(ctx, base+"/", "", "")
	}

	secretKey, fromEnv := envFallbackWithSource(*secretKeyFlag, "SCW_SECRET_KEY")
	if secretKey == "" {
		return 3, "UNKNOWN - check_scaleway requires --secret-key or SCW_SECRET_KEY"
	}
	if fromEnv && custom != "" && !strings.EqualFold(custom, scalewayAPIURL) {
		return 3, "UNKNOWN - check_scaleway refuses custom --endpoint when using ambient environment credentials"
	}
	api.headers = func(string) map[string]string {
		return map[string]string{"X-Auth-Token": secretKey, "Accept": "application/json"}
	}

	switch m {
	case "instance":
		if strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_scaleway --mode instance requires --instance-id"
		}
		var out struct {
			Server struct {
				Name  string `json:"name"`
				State string `json:"state"`
			} `json:"server"`
		}
		elapsedMs, fail := api.getJSON(ctx, "instance", fmt.Sprintf("%s/instance/v1/zones/%s/servers/%s", base, url.PathEscape(*zone), url.PathEscape(*instanceID)), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		sev := stateSeverity(scalewayInstanceStates, out.Server.State)
		return probeResultf(sev, timePerf(elapsedMs), "SCALEWAY %s - instance %s state=%s", severityWord(sev), out.Server.Name, out.Server.State)

	case "rdb", "kapsule":
		id, path, states := *instanceID, "rdb/v1/regions/%s/instances/%s", scalewayDatabaseStates
		if m == "kapsule" {
			id, path, states = *clusterID, "k8s/v1/regions/%s/clusters/%s", scalewayKapsuleStates
		}
		if strings.TrimSpace(id) == "" {
			if m == "kapsule" {
				return 3, "UNKNOWN - check_scaleway --mode kapsule requires --cluster-id"
			}
			return 3, "UNKNOWN - check_scaleway --mode rdb requires --instance-id"
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		elapsedMs, fail := api.getJSON(ctx, m, base+"/"+fmt.Sprintf(path, url.PathEscape(*region), url.PathEscape(id)), &out)
		if fail != nil {
			return fail.code, fail.output
		}
		sev := stateSeverity(states, out.Status)
		return probeResultf(sev, timePerf(elapsedMs), "SCALEWAY %s - %s %s status=%s", severityWord(sev), m, out.Name, out.Status)

	default:
		return probeResultf(3, "", "UNKNOWN - check_scaleway unsupported mode %q (status|api|instance|rdb|kapsule)", *mode)
	}
}
