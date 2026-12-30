// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

// cloudAnswer is one answer of a provider API, in the format its public documentation gives.
type cloudAnswer struct {
	name   string
	args   string
	status int // 200 when zero
	body   string
	want   int
	output string // expected in the text
	perf   string // expected in the performance data
}

func runCloudAnswers(t *testing.T, command string, cases []cloudAnswer) {
	t.Helper()
	var current cloudAnswer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if current.status != 0 {
			w.WriteHeader(current.status)
		}
		if _, err := fmt.Fprint(w, current.body); err != nil {
			t.Errorf("write answer: %v", err)
		}
	}))
	defer srv.Close()
	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	r := NewHybridRunner(WithNetPolicy(p), WithClock(clock.NewFake(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current = tc
			res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://" + command + " " + tc.args + " --endpoint " + srv.URL})
			if res.ExitCode != tc.want || !strings.Contains(res.Output, tc.output) || !strings.Contains(res.PerfdataRaw, tc.perf) {
				t.Fatalf("got exit=%d output=%q perf=%q, want exit=%d output=%q perf=%q", res.ExitCode, res.Output, res.PerfdataRaw, tc.want, tc.output, tc.perf)
			}
		})
	}
}

func TestCheckOVH_Answers(t *testing.T) {
	dedicated := func(state, power string) string {
		return fmt.Sprintf(`{"name":"ns1.eu","state":%q,"powerState":%q,"monitoring":true,"noIntervention":false,"os":"debian12_64","rootDevice":null}`, state, power)
	}
	domainInfos := func(status, expiration string) string {
		return fmt.Sprintf(`{"status":%q,"expiration":%q,"canDeleteAtExpiration":true,"contactAdmin":"ab12345-ovh","renew":{"automatic":true,"period":12}}`, status, expiration)
	}
	instance := `{"id":"i1","name":"web-1","status":%q,"region":"GRA11","monthlyBilling":null}`
	const creds = " --bearer-token tok"
	cases := []cloudAnswer{
		{name: "dedicated ok", args: "--mode dedicated --server ns1.eu", body: dedicated("ok", "poweron"), want: 0, output: "state=ok power=poweron"},
		{name: "dedicated error", args: "--mode dedicated --server ns1.eu", body: dedicated("error", "poweron"), want: 2},
		{name: "dedicated hacked", args: "--mode dedicated --server ns1.eu", body: dedicated("hackedBlocked", "poweron"), want: 2},
		{name: "dedicated switched off", args: "--mode dedicated --server ns1.eu", body: dedicated("ok", "poweroff"), want: 2},
		{name: "vps backup", args: "--mode vps --vps v1", body: `{"name":"v1","state":"backuping","slaMonitoring":true,"zone":"os-gra7"}`, want: 0},
		{name: "vps upgrade", args: "--mode vps --vps v1", body: `{"name":"v1","state":"upgrading"}`, want: 1},
		{name: "vps stopped", args: "--mode vps --vps v1", body: `{"name":"v1","state":"stopped"}`, want: 2},
		{name: "instance snapshot", args: "--mode instance --project p --instance-id i1", body: fmt.Sprintf(instance, "SNAPSHOTTING"), want: 0},
		{name: "instance reboot", args: "--mode instance --project p --instance-id i1", body: fmt.Sprintf(instance, "HARD_REBOOT"), want: 1},
		{name: "instance off", args: "--mode instance --project p --instance-id i1", body: fmt.Sprintf(instance, "SHUTOFF"), want: 2},
		{name: "database update", args: "--mode dbaas --project p --service-id d1", body: `{"id":"d1","description":"orders","status":"UPDATING"}`, want: 1, output: "dbaas orders"},
		{name: "database error", args: "--mode dbaas --project p --service-id d1", body: `{"id":"d1","description":"orders","status":"ERROR"}`, want: 2},
		{name: "kube quota", args: "--mode kube --project p --cluster-id k1", body: `{"id":"k1","name":"prod","status":"USER_QUOTA_ERROR"}`, want: 2},
		{name: "domain auto-renew", args: "--mode domain --domain example.com", body: domainInfos("autorenewInProgress", "2026-12-01"), want: 0},
		{name: "domain default warning", args: "--mode domain --domain example.com", body: domainInfos("ok", "2026-06-20"), want: 1, perf: ";30;7;0"},
		{name: "domain default critical", args: "--mode domain --domain example.com", body: domainInfos("ok", "2026-06-05"), want: 2},
		{name: "domain expired", args: "--mode domain --domain example.com", body: domainInfos("expired", "2026-12-01"), want: 2},
		// Refused credentials and quotas say nothing about the resource.
		{name: "credentials refused", args: "--mode vps --vps v1", status: 403, body: `{"class":"Client::Forbidden","message":"This credential is not valid"}`, want: 3, output: "This credential is not valid"},
		{name: "quota", args: "--mode vps --vps v1", status: 429, body: `{"message":"Too many requests"}`, want: 3},
		{name: "api failure", args: "--mode vps --vps v1", status: 500, body: `{"message":"Internal server error"}`, want: 3},
		{name: "vps missing", args: "--mode vps --vps v1", status: 404, body: `{"class":"Client::NotFound","message":"This service does not exist"}`, want: 2},
		{name: "account refused", args: "--mode me", status: 403, body: `{"message":"This credential is not valid"}`, want: 2},
	}
	for i := range cases {
		cases[i].args += creds
	}
	runCloudAnswers(t, "check_ovh", append(cases,
		cloudAnswer{name: "api", args: "--mode api", body: `1780315200`, want: 0, output: "API reachable"},
		cloudAnswer{name: "api down", args: "--mode api", status: 503, want: 2},
		cloudAnswer{name: "no credentials", args: "--mode me", want: 3},
	))
}

func TestCheckOVH_StatusPages(t *testing.T) {
	for _, page := range ovhStatusPages {
		got, err := ovhStatusURL(page)
		if err != nil || got != "https://"+page+".status-ovhcloud.com/api/v2/summary.json" {
			t.Fatalf("page %s: got %q, %v", page, got, err)
		}
	}
	if _, err := ovhStatusURL("evil.example.com/"); err == nil {
		t.Fatal("expected an unknown page to be rejected")
	}
	res := loopbackRunner().Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_ovh --mode status --page nope"})
	if res.ExitCode != 3 || !strings.Contains(res.Output, "public-cloud") {
		t.Fatalf("expected UNKNOWN with the list of pages, got %+v", res)
	}
}

func TestCheckScaleway_Answers(t *testing.T) {
	rdb := `{"id":"r1","name":"orders","status":%q,"engine":"PostgreSQL-16","is_ha_cluster":false}`
	server := `{"server":{"id":"s1","name":"web-1","state":%q,"state_detail":"","commercial_type":"PLAY2-NANO"}}`
	const creds = " --secret-key k"
	runCloudAnswers(t, "check_scaleway", []cloudAnswer{
		{name: "rdb ready", args: "--mode rdb --instance-id r1" + creds, body: fmt.Sprintf(rdb, "ready"), want: 0},
		{name: "rdb snapshot", args: "--mode rdb --instance-id r1" + creds, body: fmt.Sprintf(rdb, "snapshotting"), want: 0},
		{name: "rdb backup", args: "--mode rdb --instance-id r1" + creds, body: fmt.Sprintf(rdb, "backuping"), want: 0},
		{name: "rdb failover", args: "--mode rdb --instance-id r1" + creds, body: fmt.Sprintf(rdb, "autohealing"), want: 1},
		{name: "rdb disk full", args: "--mode rdb --instance-id r1" + creds, body: fmt.Sprintf(rdb, "disk_full"), want: 2},
		{name: "instance running", args: "--mode instance --instance-id s1" + creds, body: fmt.Sprintf(server, "running"), want: 0},
		{name: "instance standby", args: "--mode instance --instance-id s1" + creds, body: fmt.Sprintf(server, "stopped in place"), want: 2},
		{name: "kapsule without node pool", args: "--mode kapsule --cluster-id c1" + creds, body: `{"id":"c1","name":"prod","status":"pool_required"}`, want: 1},
		{name: "refused", args: "--mode rdb --instance-id r1" + creds, status: 401, body: `{"message":"authentication is denied","method":"api_key","reason":"invalid_argument","type":"denied_authentication"}`, want: 3, output: "denied"},
		{name: "missing", args: "--mode rdb --instance-id r1" + creds, status: 404, body: `{"message":"resource is not found","resource":"instance","type":"not_found"}`, want: 2},
		{name: "api", args: "--mode api", body: `{}`, want: 0},
	})
}

func TestCheckCloudflare_Answers(t *testing.T) {
	const creds = " --api-token tok"
	pool := `{"success":true,"errors":[],"messages":[],"result":{"pool_id":"p1","pop_health":{%s}}}`
	runCloudAnswers(t, "check_cloudflare", []cloudAnswer{
		{name: "token active", args: "--mode token" + creds, body: `{"success":true,"errors":[],"messages":[{"code":10000,"message":"This API Token is valid and active"}],"result":{"id":"t1","status":"active"}}`, want: 0},
		{name: "token unknown", args: "--mode token" + creds, status: 400, body: `{"success":false,"errors":[{"code":6003,"message":"Invalid request headers"}],"messages":[],"result":null}`, want: 2, output: "token refused (HTTP 400"},
		{name: "token disabled", args: "--mode token" + creds, body: `{"success":true,"errors":[],"result":{"id":"t1","status":"disabled"}}`, want: 2},
		{name: "token quota", args: "--mode token" + creds, status: 429, body: `{"success":false}`, want: 3},
		{name: "zone pending", args: "--mode zone --zone-id z1" + creds, body: `{"success":true,"result":{"id":"z1","name":"example.com","status":"pending","paused":false}}`, want: 1},
		{name: "zone refused", args: "--mode zone --zone-id z1" + creds, status: 403, body: `{"success":false,"errors":[{"code":9109,"message":"Unauthorized to access requested resource"}]}`, want: 3},
		{name: "latency in seconds", args: "--mode zone --zone-id z1 -w 2 -c 5" + creds, body: `{"success":true,"result":{"name":"example.com","status":"active"}}`, want: 0, perf: ";2000;5000;0"},
		{name: "pool partial", args: "--mode pool --account-id a --pool-id p1" + creds, body: fmt.Sprintf(pool, `"CDG":{"healthy":true,"origins":[{"192.0.2.1":{"healthy":true,"rtt":"12.1ms"}}]},"FRA":{"healthy":false,"origins":[]}`), want: 1, perf: "healthy_pops=1 total_pops=2"},
		{name: "pool down", args: "--mode pool --account-id a --pool-id p1" + creds, body: fmt.Sprintf(pool, `"CDG":{"healthy":false}`), want: 2},
		{name: "pool without monitor", args: "--mode pool --account-id a --pool-id p1" + creds, body: fmt.Sprintf(pool, ``), want: 3},
		{name: "api", args: "--mode api", body: `{"success":true,"result":{"ipv4_cidrs":["192.0.2.0/24"]}}`, want: 0},
	})
}

func TestCheckAWS_Answers(t *testing.T) {
	const creds = " --region eu-west-1 --access-key AKIAEXAMPLE --secret-key s"
	ec2 := func(state, system, instance, events string) string {
		return `<?xml version="1.0"?><DescribeInstanceStatusResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><instanceStatusSet><item><instanceId>i-1</instanceId><availabilityZone>eu-west-1a</availabilityZone>` +
			events + `<instanceState><code>16</code><name>` + state + `</name></instanceState><systemStatus><status>` + system + `</status></systemStatus><instanceStatus><status>` + instance + `</status></instanceStatus></item></instanceStatusSet></DescribeInstanceStatusResponse>`
	}
	event := `<eventsSet><item><instanceEventId>e1</instanceEventId><code>system-reboot</code><description>%sscheduled reboot</description><notBefore>2026-06-02T00:00:00.000Z</notBefore></item></eventsSet>`
	rds := `<DescribeDBInstancesResponse xmlns="http://rds.amazonaws.com/doc/2014-10-31/"><DescribeDBInstancesResult><DBInstances><DBInstance><DBInstanceIdentifier>db-1</DBInstanceIdentifier><DBInstanceStatus>%s</DBInstanceStatus><MultiAZ>true</MultiAZ><AllocatedStorage>100</AllocatedStorage></DBInstance></DBInstances></DescribeDBInstancesResult></DescribeDBInstancesResponse>`
	failure := `<ErrorResponse xmlns="http://rds.amazonaws.com/doc/2014-10-31/"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>r</RequestId></ErrorResponse>`
	ec2Failure := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<Response><Errors><Error><Code>%s</Code><Message>%s</Message></Error></Errors><RequestID>r</RequestID></Response>`
	runCloudAnswers(t, "check_aws", []cloudAnswer{
		{name: "ec2 running", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("running", "ok", "ok", ""), want: 0},
		{name: "ec2 starting", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("pending", "not-applicable", "not-applicable", ""), want: 1},
		{name: "ec2 stopped", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("stopped", "not-applicable", "not-applicable", ""), want: 2},
		{name: "ec2 event", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("running", "ok", "ok", fmt.Sprintf(event, "")), want: 1, output: "system-reboot", perf: "events=1"},
		{name: "ec2 finished event", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("running", "ok", "ok", fmt.Sprintf(event, "[Completed] ")), want: 0, perf: "events=0"},
		{name: "ec2 canceled event", args: "--mode ec2 --instance-id i-1" + creds, body: ec2("running", "ok", "ok", fmt.Sprintf(event, "[Canceled] ")), want: 0},
		{name: "ec2 unknown instance", args: "--mode ec2 --instance-id i-1" + creds, status: 400, body: fmt.Sprintf(ec2Failure, "InvalidInstanceID.NotFound", "The instance ID 'i-1' does not exist"), want: 2, output: "InvalidInstanceID.NotFound"},
		{name: "ec2 refused", args: "--mode ec2 --instance-id i-1" + creds, status: 403, body: fmt.Sprintf(ec2Failure, "UnauthorizedOperation", "You are not authorized to perform this operation."), want: 3},
		{name: "rds backup", args: "--mode rds --db-instance db-1" + creds, body: fmt.Sprintf(rds, "backing-up"), want: 0},
		{name: "rds log exports", args: "--mode rds --db-instance db-1" + creds, body: fmt.Sprintf(rds, "configuring-log-exports"), want: 0},
		{name: "rds maintenance", args: "--mode rds --db-instance db-1" + creds, body: fmt.Sprintf(rds, "maintenance"), want: 1},
		{name: "rds storage full", args: "--mode rds --db-instance db-1" + creds, body: fmt.Sprintf(rds, "storage-full"), want: 2},
		{name: "rds unknown", args: "--mode rds --db-instance db-1" + creds, status: 404, body: fmt.Sprintf(failure, "DBInstanceNotFound", "DBInstance db-1 not found."), want: 2},
		{name: "rds throttled", args: "--mode rds --db-instance db-1" + creds, status: 400, body: fmt.Sprintf(failure, "Throttling", "Rate exceeded"), want: 3, output: "Throttling: Rate exceeded"},
		{name: "expired token on a resource", args: "--mode rds --db-instance db-1" + creds, status: 403, body: fmt.Sprintf(failure, "ExpiredToken", "The security token included in the request is expired"), want: 3},
		{name: "expired token on the account", args: "--mode sts" + creds, status: 403, body: fmt.Sprintf(failure, "ExpiredToken", "The security token included in the request is expired"), want: 2},
		{name: "s3 missing", args: "--mode s3 --bucket b" + creds, status: 404, want: 2},
		{name: "s3 refused", args: "--mode s3 --bucket b" + creds, status: 403, want: 3},
	})
}

func TestCheckGCP_Answers(t *testing.T) {
	const creds = " --access-token tok --project p"
	const metric = "--mode monitoring --metric-type loadbalancing.googleapis.com/https/total_latencies -w 200 -c 500" + creds
	series := func(zone, value string) string {
		return `{"metric":{"type":"m","labels":{"response_code":"200"}},"resource":{"type":"r","labels":{"project_id":"p","zone":"` + zone + `"}},"metricKind":"GAUGE","points":[{"interval":{"startTime":"2026-06-01T11:59:00Z","endTime":"2026-06-01T12:00:00Z"},"value":` + value + `},{"value":{"doubleValue":9999}}]}`
	}
	list := func(items ...string) string { return `{"timeSeries":[` + strings.Join(items, ",") + `],"unit":"ms"}` }
	incident := `[{"id":"x","service_name":"Multiple Products","external_desc":"Errors","severity":"%s","status_impact":"%s","affected_products":[{"title":"Google Compute Engine","id":"g"}],"currently_affected_locations":[{"title":"%s","id":"%s"}]}]`
	runCloudAnswers(t, "check_gcp", []cloudAnswer{
		{name: "distribution", args: metric, body: list(series("a", `{"distributionValue":{"count":"12","mean":640.5,"bucketCounts":["12"]}}`)), want: 2, output: "=640.5"},
		{name: "distribution without sample", args: metric, body: list(series("a", `{"distributionValue":{}}`)), want: 2, output: "=9999"},
		{name: "integer", args: metric, body: list(series("a", `{"int64Value":"250"}`)), want: 1, perf: "=250;200;500"},
		{name: "boolean", args: metric, body: list(series("a", `{"boolValue":true}`)), want: 0, output: "=1"},
		{name: "text", args: metric, body: list(series("a", `{"stringValue":"on"}`)), want: 3},
		{name: "worst series", args: metric, body: list(series("a", `{"doubleValue":10}`), series("b", `{"doubleValue":510}`), series("c", `{"doubleValue":20}`)), want: 2, output: "zone=b", perf: "series=3"},
		{name: "no series", args: metric, body: `{}`, want: 3},
		{name: "too many series", args: metric, body: `{"timeSeries":[` + series("a", `{"doubleValue":10}`) + `],"nextPageToken":"n"}`, want: 3},
		{name: "vm stopped", args: "--mode gce --zone z --instance v" + creds, body: `{"kind":"compute#instance","name":"v","status":"TERMINATED"}`, want: 2},
		{name: "vm repairing", args: "--mode gce --zone z --instance v" + creds, body: `{"name":"v","status":"REPAIRING"}`, want: 1},
		{name: "sql suspended", args: "--mode cloudsql --instance s" + creds, body: `{"kind":"sql#instance","name":"s","state":"SUSPENDED"}`, want: 2},
		{name: "insufficient scope", args: "--mode gce --zone z --instance v" + creds, status: 403, body: `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED"}}`, want: 3},
		{name: "incident in the region", args: "--mode status --region europe-west1", body: fmt.Sprintf(incident, "high", "SERVICE_DISRUPTION", "Belgium (europe-west1)", "europe-west1"), want: 2},
		{name: "incident elsewhere", args: "--mode status --region europe-west1", body: fmt.Sprintf(incident, "high", "SERVICE_DISRUPTION", "Tokyo (asia-northeast1)", "asia-northeast1"), want: 0},
		{name: "global incident", args: "--mode status --region europe-west1", body: fmt.Sprintf(incident, "medium", "SERVICE_DISRUPTION", "Global", "global"), want: 1},
		{name: "product", args: "--mode status --product compute", body: fmt.Sprintf(incident, "low", "SERVICE_INFORMATION", "Global", "global"), want: 0, perf: "incidents=1"},
		{name: "api", args: "--mode api", body: `{"keys":[]}`, want: 0},
	})
}

func TestCheckGCP_Scopes(t *testing.T) {
	scopes := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, claims, _ := strings.Cut(r.FormValue("assertion"), ".")
		claims, _, _ = strings.Cut(claims, ".")
		raw, err := base64.RawURLEncoding.DecodeString(claims)
		var out struct{ Scope string }
		if err != nil || json.Unmarshal(raw, &out) != nil {
			t.Errorf("invalid assertion: %v", err)
		}
		scopes <- out.Scope
		_, _ = fmt.Fprint(w, `{"access_token":"t","expires_in":3599,"token_type":"Bearer"}`)
	}))
	defer srv.Close()
	credDir := t.TempDir()
	credFile := filepath.Join(credDir, "sa.json")
	sa, err := json.Marshal(map[string]string{"client_email": "scopes@p.iam.gserviceaccount.com", "private_key": testRSAKeyPEM(t), "project_id": "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credFile, sa, 0o600); err != nil {
		t.Fatal(err)
	}
	r := loopbackRunner()
	r.SetCredentialsDir(credDir)
	for mode, want := range map[string]string{
		"monitoring --metric-type m":  "https://www.googleapis.com/auth/monitoring.read",
		"gce --zone z --instance v":   "https://www.googleapis.com/auth/compute.readonly",
		"cloudsql --instance s":       "https://www.googleapis.com/auth/sqlservice.admin",
		"gcs --bucket b --object o/p": "https://www.googleapis.com/auth/devstorage.read_only",
	} {
		r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_gcp --mode " + mode + " --credentials-file " + filepath.ToSlash(credFile) + " --token-url " + srv.URL + "/token --endpoint " + srv.URL})
		select {
		case got := <-scopes:
			if got != want {
				t.Fatalf("%s: got scope %q, want %q", mode, got, want)
			}
		default:
			t.Fatalf("%s: no token requested", mode)
		}
	}
}

func TestCheckAzure_Answers(t *testing.T) {
	const creds = " --access-token tok --subscription-id sub --resource-group rg"
	health := `{"id":"x","name":"current","properties":{"availabilityState":%q,"title":"t","summary":"There aren't any known problems","reasonType":""}}`
	vm := `{"vmAgent":{},"statuses":[{"code":"ProvisioningState/succeeded","level":"Info"},{"code":"PowerState/%s","level":"Info"}]}`
	aks := `{"name":"c","properties":{"provisioningState":%q,"powerState":{"code":%q}}}`
	monitor := "--mode monitor --resource-id /subscriptions/sub/x --metric 'Percentage CPU' -w 70 -c 90" + creds
	runCloudAnswers(t, "check_azure", []cloudAnswer{
		{name: "available", args: "--mode resource-health --resource-id /subscriptions/sub/x" + creds, body: fmt.Sprintf(health, "Available"), want: 0},
		{name: "degraded", args: "--mode resource-health --resource-id /subscriptions/sub/x" + creds, body: fmt.Sprintf(health, "Degraded"), want: 1},
		{name: "unavailable", args: "--mode resource-health --resource-id /subscriptions/sub/x" + creds, body: fmt.Sprintf(health, "Unavailable"), want: 2},
		{name: "vm running", args: "--mode vm --vm v" + creds, body: fmt.Sprintf(vm, "running"), want: 0},
		{name: "vm deallocated", args: "--mode vm --vm v" + creds, body: fmt.Sprintf(vm, "deallocated"), want: 2},
		{name: "aks update", args: "--mode aks --cluster c" + creds, body: fmt.Sprintf(aks, "Updating", "Running"), want: 1},
		{name: "aks stopped", args: "--mode aks --cluster c" + creds, body: fmt.Sprintf(aks, "Succeeded", "Stopped"), want: 2},
		{name: "last point is still empty", args: monitor, body: `{"cost":14,"timespan":"a/b","interval":"PT1M","value":[{"id":"x","type":"t","name":{"value":"Percentage CPU"},"unit":"Percent","timeseries":[{"metadatavalues":[],"data":[{"timeStamp":"2026-06-01T11:58:00Z","average":75.5},{"timeStamp":"2026-06-01T11:59:00Z"}]}],"errorCode":"Success"}]}`, want: 1, perf: "percentage_cpu=75.5;70;90"},
		{name: "refused", args: monitor, status: 403, body: `{"error":{"code":"AuthorizationFailed","message":"The client does not have authorization to perform action"}}`, want: 3},
		{name: "expired", args: monitor, status: 401, body: `{"error":{"code":"ExpiredAuthenticationToken","message":"The access token has expired"}}`, want: 3},
		{name: "vm missing", args: "--mode vm --vm v" + creds, status: 404, body: `{"error":{"code":"ResourceNotFound","message":"The Resource was not found"}}`, want: 2},
		{name: "api", args: "--mode api", body: `{"portal":"https://portal.azure.com"}`, want: 0},
	})
}

func TestAzureTimespan(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for raw, want := range map[string]string{
		"PT15M":   "2026-06-01T11:45:00Z/2026-06-01T12:00:00Z",
		"pt1h30m": "2026-06-01T10:30:00Z/2026-06-01T12:00:00Z",
		"P1D":     "2026-05-31T12:00:00Z/2026-06-01T12:00:00Z",
		"2026-05-01T00:00:00Z/2026-05-02T00:00:00Z": "2026-05-01T00:00:00Z/2026-05-02T00:00:00Z",
	} {
		if got, err := azureTimespan(raw, now); err != nil || got != want {
			t.Errorf("azureTimespan(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "15m", "P", "PT0M", "PT99999999999999999999M"} {
		if got, err := azureTimespan(raw, now); err == nil {
			t.Errorf("azureTimespan(%q) = %q, want an error", raw, got)
		}
	}
}

// The structure is the one of the public pages: groups, components of the same name in several
// groups, planned maintenance and incidents linked to components.
const statusPageAnswer = `{
	"page":{"id":"p","name":"Provider"},
	"status":{"indicator":"major","description":"Partial System Outage"},
	"components":[
		{"id":"g1","name":"Cloudflare Sites and Services","status":"operational","group":true,"group_id":null},
		{"id":"g2","name":"Databases || PostgreSQL","status":"major_outage","group":true,"group_id":null},
		{"id":"g3","name":"Web hosting","status":"major_outage","group":true,"group_id":null},
		{"id":"c1","name":"GRA","status":"operational","group":false,"group_id":"g1"},
		{"id":"c2","name":"GRA","status":"under_maintenance","group":false,"group_id":"g2"},
		{"id":"c3","name":"SBG","status":"partial_outage","group":false,"group_id":"g2"},
		{"id":"c4","name":"Mail","status":"major_outage","group":false,"group_id":"g3"}
	],
	"incidents":[
		{"name":"Mail | hosting down","status":"identified","impact":"critical","components":[{"id":"c4","name":"Mail"}]},
		{"name":"Old","status":"resolved","impact":"critical","components":[{"id":"c1","name":"GRA"}]}
	]}`

func TestCheckStatuspage_Answers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone/api/v2/summary.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprint(w, statusPageAnswer)
	}))
	defer srv.Close()
	r := loopbackRunner()
	for _, tc := range []struct {
		name, command string
		want          int
		output, perf  string
	}{
		{"whole page", "check_statuspage -u " + srv.URL, 2, "Web hosting / Mail=major_outage", "components_total=4 degraded=1 outage=1 maintenance=1 incidents=1"},
		{"the separator of performance data is kept out of the text", "check_statuspage -u " + srv.URL, 2, "Mail ¦ hosting down", "time="},
		{"group and component", "check_statuspage -u " + srv.URL + " --component 'postgresql / sbg'", 1, "Databases / PostgreSQL / SBG=partial_outage", "components_total=1"},
		{"maintenance of a chosen component", "check_statuspage -u " + srv.URL + " --component 'postgresql / gra'", 1, "under_maintenance", "maintenance=1 incidents=0"},
		{"incident of another component", "check_statuspage -u " + srv.URL + " --component 'services / gra'", 0, "1 component(s) operational", "incidents=0"},
		{"main group", "check_cloudflare --mode status --endpoint " + srv.URL, 0, "1 component(s) operational", "components_total=1"},
		{"page moved", "check_statuspage -u " + srv.URL + "/gone", 3, "HTTP 404", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := r.Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://" + tc.command})
			if res.ExitCode != tc.want || !strings.Contains(res.Output, tc.output) || !strings.Contains(res.PerfdataRaw, tc.perf) {
				t.Fatalf("got exit=%d output=%q perf=%q", res.ExitCode, res.Output, res.PerfdataRaw)
			}
		})
	}
}

// The planned maintenance of a few components puts the whole page in maintenance.
func TestCheckStatuspage_PageInMaintenance(t *testing.T) {
	runCloudAnswers(t, "check_scaleway", []cloudAnswer{{
		name: "maintenance", args: "--mode status", want: 0, output: "1 component(s) operational, 1 in maintenance", perf: "maintenance=1",
		body: `{"status":{"indicator":"maintenance","description":"Service Under Maintenance"},"components":[{"id":"a","name":"A","status":"operational","group":false},{"id":"b","name":"B","status":"under_maintenance","group":false}],"incidents":[]}`,
	}})
}

func TestProbeText(t *testing.T) {
	if _, got := probeResultf(1, "time=1ms", "a|b\r\nc\td"); got != "a¦b c d | time=1ms" {
		t.Fatalf("got %q", got)
	}
	for limit := range 12 {
		if got := truncateSnippet("élévation €", limit); !utf8.ValidString(got) {
			t.Fatalf("limit %d cuts a character: %q", limit, got)
		}
	}
	if got := formatNumber(1038720); got != "1038720" {
		t.Fatalf("got %q", got)
	}
}

func TestCheckAzure_RequestPeriod(t *testing.T) {
	queries := make(chan url.Values, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		_, _ = fmt.Fprint(w, `{"value":[]}`)
	}))
	defer srv.Close()
	res := loopbackRunner().Execute(context.Background(), domain.CheckRequest{CommandLine: "builtin://check_azure --mode monitor --access-token t --resource-id x --metric m --endpoint " + srv.URL})
	if res.ExitCode != 3 {
		t.Fatalf("expected UNKNOWN without any point, got %+v", res)
	}
	start, end, ok := strings.Cut((<-queries).Get("timespan"), "/")
	from, errFrom := time.Parse(time.RFC3339, start)
	to, errTo := time.Parse(time.RFC3339, end)
	if !ok || errFrom != nil || errTo != nil || to.Sub(from) != 15*time.Minute {
		t.Fatalf("Azure Monitor expects start/end, got %q/%q", start, end)
	}
}
