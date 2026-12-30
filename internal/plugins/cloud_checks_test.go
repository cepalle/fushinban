// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

func testRSAKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
}

func TestCloudChecks_BlockIMDSByDefault(t *testing.T) {
	r := NewHybridRunner()
	ctx := context.Background()
	cmds := []string{
		"builtin://check_aws --mode s3 --bucket b --endpoint http://169.254.169.254 --access-key ak --secret-key sk",
		"builtin://check_gcp --mode status --endpoint http://169.254.169.254/incidents.json",
		"builtin://check_ovh --mode status --endpoint http://169.254.169.254/api/v2/summary.json",
		"builtin://check_azure --mode resource-health --resource-id sub/1 --access-token tok --endpoint http://169.254.169.254",
		"builtin://check_scaleway --mode status --endpoint http://169.254.169.254/api/v2/summary.json",
		"builtin://check_cloudflare --mode status --endpoint http://169.254.169.254/api/v2/summary.json",
	}
	for _, cmd := range cmds {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode != 2 || !strings.Contains(strings.ToLower(res.Output), "blocked") {
			t.Fatalf("expected IMDS blocked for %q, got %+v", cmd, res)
		}
	}

	// Token-exchange SSRF/IMDS blocks on Azure and GCP must also return CRITICAL (2), not UNKNOWN (3).
	credDir := t.TempDir()
	credFile := filepath.Join(credDir, "sa.json")
	r.SetCredentialsDir(credDir)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	saJSON, err := json.Marshal(map[string]string{
		"client_email": "svc@example.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})),
		"token_uri":    "http://169.254.169.254/token",
		"project_id":   "p1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credFile, saJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	authIMDS := []string{
		"builtin://check_azure --mode resource-health --resource-id sub/1 --tenant-id t --client-id c --client-secret s --auth-endpoint http://169.254.169.254 --endpoint http://169.254.169.254",
		"builtin://check_gcp --mode gce --project p1 --zone europe-west1-b --instance vm1 --credentials-file " + credFile + " --token-url http://169.254.169.254/token --endpoint http://169.254.169.254",
	}
	for _, cmd := range authIMDS {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode != 2 || !strings.Contains(strings.ToLower(res.Output), "blocked") {
			t.Fatalf("expected auth IMDS blocked with exit 2 for %q, got %+v", cmd, res)
		}
	}
	// Missing credentials must still return UNKNOWN (3).
	for _, cmd := range []string{
		"builtin://check_azure --mode resource-health --resource-id sub/1",
		"builtin://check_gcp --mode gce --project p1 --zone europe-west1-b --instance vm1",
	} {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode != 3 {
			t.Fatalf("expected missing credentials UNKNOWN (3) for %q, got %+v", cmd, res)
		}
	}
}

func TestCheckAWS_SigV4AndAllModes(t *testing.T) {
	var sawSigV4 atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") || !strings.Contains(auth, "Signature=") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, "<Error>bad sig</Error>")
			return
		}
		if r.Header.Get("X-Amz-Date") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		sawSigV4.Add(1)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		switch r.URL.Query().Get("Action") {
		case "GetCallerIdentity":
			_, _ = fmt.Fprint(w, `<GetCallerIdentityResponse><GetCallerIdentityResult><Account>123456789012</Account><Arn>arn:aws:iam::123456789012:user/mon</Arn></GetCallerIdentityResult></GetCallerIdentityResponse>`)
		case "DescribeInstanceStatus":
			_, _ = fmt.Fprint(w, `<DescribeInstanceStatusResponse><instanceStatusSet><item><instanceId>i-abc</instanceId><instanceState><name>running</name></instanceState><systemStatus><status>ok</status></systemStatus><instanceStatus><status>impaired</status></instanceStatus></item></instanceStatusSet></DescribeInstanceStatusResponse>`)
		case "DescribeDBInstances":
			_, _ = fmt.Fprint(w, `<DescribeDBInstancesResponse><DescribeDBInstancesResult><DBInstances><DBInstance><DBInstanceIdentifier>db-1</DBInstanceIdentifier><DBInstanceStatus>available</DBInstanceStatus><MultiAZ>true</MultiAZ><AllocatedStorage>100</AllocatedStorage></DBInstance></DBInstances></DescribeDBInstancesResult></DescribeDBInstancesResponse>`)
		case "GetMetricStatistics":
			_, _ = fmt.Fprint(w, `<GetMetricStatisticsResponse><GetMetricStatisticsResult><Datapoints><member><Timestamp>2026-01-01T12:00:00Z</Timestamp><Average>85.5</Average><Unit>Percent</Unit></member></Datapoints></GetMetricStatisticsResult></GetMetricStatisticsResponse>`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	r := loopbackRunner()
	ctx := context.Background()
	base := " --region eu-west-1 --access-key AKIAEXAMPLE --secret-key SECRETEXAMPLE --endpoint " + srv.URL

	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_aws --mode sts" + base}); res.ExitCode != 0 {
		t.Fatalf("STS failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_aws --mode ec2 --instance-id i-abc" + base}); res.ExitCode != 2 {
		t.Fatalf("expected EC2 impaired CRITICAL, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_aws --mode rds --db-instance db-1" + base}); res.ExitCode != 0 {
		t.Fatalf("RDS failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_aws --mode cloudwatch --metric CPUUtilization --dimension InstanceId=i-abc -w 70 -c 90" + base}); res.ExitCode != 1 || !strings.Contains(res.PerfdataRaw, "cpuutilization=85.50") {
		t.Fatalf("expected CloudWatch WARNING cpuutilization=85.50, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_aws --mode s3 --bucket my-bucket --key health.txt" + base}); res.ExitCode != 0 {
		t.Fatalf("S3 failed: %+v", res)
	}
	if sawSigV4.Load() != 5 {
		t.Fatalf("expected 5 SigV4 signed requests, got %d", sawSigV4.Load())
	}
}

func TestCheckGCP_JWTExchangeCacheAndModes(t *testing.T) {
	pemKey := testRSAKeyPEM(t)

	var tokenCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token" && r.Method == http.MethodPost:
			tokenCalls.Add(1)
			_ = r.ParseForm()
			if r.FormValue("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.FormValue("assertion"), ".") != 2 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "gcp-tok-1", "expires_in": 3600})
		case r.URL.Path == "/incidents.json":
			_, _ = fmt.Fprint(w, `[{"external_desc":"Compute issue","service_name":"Compute Engine","severity":"high","status_impact":"SERVICE_OUTAGE","end":"","currently_affected_locations":[{"id":"europe-west1"}]}]`)
		case r.Header.Get("Authorization") != "Bearer gcp-tok-1":
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasPrefix(r.URL.Path, "/v3/projects/p1/timeSeries"):
			_, _ = fmt.Fprint(w, `{"timeSeries":[{"points":[{"value":{"doubleValue":0.82}}]}]}`)
		case strings.HasPrefix(r.URL.Path, "/compute/v1/projects/p1/zones/europe-west1-b/instances/vm1"):
			_, _ = fmt.Fprint(w, `{"name":"vm1","status":"RUNNING"}`)
		case strings.HasPrefix(r.URL.Path, "/v1/projects/p1/instances/sql1"):
			_, _ = fmt.Fprint(w, `{"name":"sql1","state":"RUNNABLE"}`)
		case strings.HasPrefix(r.URL.Path, "/storage/v1/b/my-gcs"):
			_, _ = fmt.Fprint(w, `{"name":"my-gcs"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	credDir := t.TempDir()
	credPath := filepath.Join(credDir, "sa.json")
	credJSON, _ := json.Marshal(map[string]string{
		"client_email": "mon@p1.iam.gserviceaccount.com",
		"private_key":  pemKey,
		"token_uri":    srv.URL + "/token",
		"project_id":   "p1",
	})
	if err := os.WriteFile(credPath, credJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	r := loopbackRunner()
	r.SetCredentialsDir(credDir)
	ctx := context.Background()

	// Status mode (zero creds) -> CRITICAL outage
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode status --region europe-west1 --endpoint " + srv.URL + "/incidents.json"}); res.ExitCode != 2 {
		t.Fatalf("expected GCP status CRITICAL, got %+v", res)
	}
	// Other region -> OK
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode status --region us-central1 --endpoint " + srv.URL + "/incidents.json"}); res.ExitCode != 0 {
		t.Fatalf("expected GCP status OK for unaffected region, got %+v", res)
	}

	common := " --credentials-file " + credPath + " --endpoint " + srv.URL + " --token-url " + srv.URL + "/token"
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode monitoring --metric-type compute.googleapis.com/instance/cpu/utilization -w 0.7 -c 0.9" + common}); res.ExitCode != 1 {
		t.Fatalf("expected GCP monitoring WARNING, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode gce --zone europe-west1-b --instance vm1" + common}); res.ExitCode != 0 {
		t.Fatalf("expected GCP GCE OK, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode cloudsql --instance sql1" + common}); res.ExitCode != 0 {
		t.Fatalf("expected GCP CloudSQL OK, got %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode gcs --bucket my-gcs" + common}); res.ExitCode != 0 {
		t.Fatalf("expected GCP GCS OK, got %+v", res)
	}
	// Each Google API needs its own scope, hence one token per API.
	if tokenCalls.Load() != 4 {
		t.Fatalf("expected one OAuth2 token per API (4 calls), got %d", tokenCalls.Load())
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_gcp --mode gcs --bucket my-gcs" + common}); res.ExitCode != 0 || tokenCalls.Load() != 4 {
		t.Fatalf("expected the OAuth2 token to be cached, got %d calls and %+v", tokenCalls.Load(), res)
	}
}

func TestCheckOVH_SignClockSyncAndModes(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	serverTS := now.Add(42 * time.Second).Unix()
	var timeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/time" {
			timeCalls.Add(1)
			_, _ = fmt.Fprint(w, strconv.FormatInt(serverTS, 10))
			return
		}
		if r.URL.Path == "/api/v2/summary.json" {
			_, _ = fmt.Fprint(w, `{"status":{"indicator":"none","description":"All Systems Operational"},"components":[{"name":"GRA","status":"operational","group":false}],"incidents":[]}`)
			return
		}
		fullURL := "http://" + r.Host + r.URL.RequestURI()
		wantTS := strconv.FormatInt(serverTS, 10)
		wantSig := ovhSignature("appsec", "conskey", http.MethodGet, fullURL, "", serverTS)
		if r.Header.Get("X-Ovh-Timestamp") != wantTS || r.Header.Get("X-Ovh-Signature") != wantSig || r.Header.Get("X-Ovh-Application") != "appkey" || r.Header.Get("X-Ovh-Consumer") != "conskey" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, "bad ovh sig: got ts=%s sig=%s", r.Header.Get("X-Ovh-Timestamp"), r.Header.Get("X-Ovh-Signature"))
			return
		}
		switch r.URL.Path {
		case "/me":
			_, _ = fmt.Fprint(w, `{"nichandle":"ab12345-ovh","ovhSubsidiary":"FR"}`)
		case "/cloud/project/proj1/instance/inst1":
			_, _ = fmt.Fprint(w, `{"name":"web-gra-1","status":"ACTIVE","region":"GRA11"}`)
		case "/cloud/project/proj1/database/postgresql/db1":
			_, _ = fmt.Fprint(w, `{"description":"pg","status":"READY","engine":"postgresql"}`)
		case "/cloud/project/proj1/kube/k1":
			_, _ = fmt.Fprint(w, `{"name":"prod-k8s","status":"READY","region":"GRA9"}`)
		case "/dedicated/server/ns1.ip-1-2-3.eu":
			_, _ = fmt.Fprint(w, `{"name":"ns1.ip-1-2-3.eu","state":"ok","powerState":"poweron","monitoring":true,"os":"debian12_64","region":"eu-west-gra","professionalUse":false}`)
		case "/vps/vps-123.ovh.net":
			_, _ = fmt.Fprint(w, `{"name":"vps-123.ovh.net","state":"running"}`)
		case "/domain/example.com/serviceInfos":
			_, _ = fmt.Fprint(w, `{"status":"ok","expiration":"2026-06-15"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := netguard.MonitoringPolicy()
	p.AllowLoopback = true
	r := NewHybridRunner(WithNetPolicy(p), WithClock(clock.NewFake(now)))
	ctx := context.Background()

	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_ovh --mode status --endpoint " + srv.URL}); res.ExitCode != 0 {
		t.Fatalf("OVH status failed: %+v", res)
	}
	base := " --endpoint " + srv.URL + " --app-key appkey --app-secret appsec --consumer-key conskey"
	for _, tc := range []struct {
		args string
		want int
	}{
		{"--mode me", 0},
		{"--mode instance --project proj1 --instance-id inst1", 0},
		{"--mode dbaas --project proj1 --service-id db1", 0},
		{"--mode kube --project proj1 --cluster-id k1", 0},
		{"--mode dedicated --server ns1.ip-1-2-3.eu", 0},
		{"--mode vps --vps vps-123.ovh.net", 0},
		{"--mode domain --domain example.com -w 30 -c 7", 1}, // expires in 14 days
	} {
		if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_ovh " + tc.args + base}); res.ExitCode != tc.want {
			t.Fatalf("OVH %s got exit=%d want=%d: %s", tc.args, res.ExitCode, tc.want, res.Output)
		}
	}
	if timeCalls.Load() != 1 {
		t.Fatalf("expected OVH /auth/time cached (1 call), got %d", timeCalls.Load())
	}
}

func TestCheckAzure_OAuthCacheAndModes(t *testing.T) {
	var tokCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/tenant-1/oauth2/v2.0/token" && r.Method == http.MethodPost:
			tokCalls.Add(1)
			_ = r.ParseForm()
			if r.FormValue("client_id") != "cid" || r.FormValue("client_secret") != "csec" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "az-tok-1", "expires_in": 3600})
		case r.Header.Get("Authorization") != "Bearer az-tok-1":
			w.WriteHeader(http.StatusUnauthorized)
		case strings.Contains(r.URL.Path, "Microsoft.ResourceHealth"):
			_, _ = fmt.Fprint(w, `{"properties":{"availabilityState":"Available","summary":"Healthy"}}`)
		case strings.Contains(r.URL.Path, "virtualMachines/vm1/instanceView"):
			_, _ = fmt.Fprint(w, `{"statuses":[{"code":"PowerState/running","displayStatus":"VM running"}]}`)
		case strings.Contains(r.URL.Path, "microsoft.insights/metrics"):
			_, _ = fmt.Fprint(w, `{"value":[{"timeseries":[{"data":[{"average":92.1}]}]}]}`)
		case strings.Contains(r.URL.Path, "managedClusters/aks1"):
			_, _ = fmt.Fprint(w, `{"properties":{"provisioningState":"Succeeded","powerState":{"code":"Running"}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	r := loopbackRunner()
	ctx := context.Background()
	base := " --tenant-id tenant-1 --client-id cid --client-secret csec --subscription-id sub-1 --endpoint " + srv.URL + " --auth-endpoint " + srv.URL
	for _, tc := range []struct {
		args string
		want int
	}{
		{"--mode resource-health --resource-id subscriptions/sub-1/resourceGroups/rg/providers/Microsoft.Web/sites/app", 0},
		{"--mode vm --resource-group rg --vm vm1", 0},
		{"--mode monitor --resource-id subscriptions/sub-1/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm1 --metric 'Percentage CPU' -w 70 -c 90", 2},
		{"--mode aks --resource-group rg --cluster aks1", 0},
	} {
		if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_azure " + tc.args + base}); res.ExitCode != tc.want {
			t.Fatalf("Azure %s got exit=%d want=%d: %s", tc.args, res.ExitCode, tc.want, res.Output)
		}
	}
	if tokCalls.Load() != 1 {
		t.Fatalf("expected Azure OAuth token cached (1 call), got %d", tokCalls.Load())
	}
}

func TestCheckScalewayAndCloudflare(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/summary.json":
			_, _ = fmt.Fprint(w, `{"status":{"indicator":"none","description":"All Systems Operational"},"components":[{"name":"Edge","status":"operational","group":false}],"incidents":[]}`)
		case "/instance/v1/zones/fr-par-1/servers/scw-1":
			if r.Header.Get("X-Auth-Token") != "scw-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"server":{"name":"app-1","state":"running"}}`)
		case "/rdb/v1/regions/fr-par/instances/rdb-1":
			_, _ = fmt.Fprint(w, `{"name":"db-1","status":"ready"}`)
		case "/k8s/v1/regions/fr-par/clusters/kaps-1":
			_, _ = fmt.Fprint(w, `{"name":"kaps","status":"creating"}`)
		case "/user/tokens/verify":
			if r.Header.Get("Authorization") != "Bearer cf-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"success":true,"result":{"status":"active"}}`)
		case "/zones/z1":
			_, _ = fmt.Fprint(w, `{"success":true,"result":{"name":"example.com","status":"active"}}`)
		case "/accounts/a1/load_balancers/pools/p1/health":
			_, _ = fmt.Fprint(w, `{"success":true,"result":{"pop_health":{"CDG":{"healthy":true},"FRA":{"healthy":false}}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	r := loopbackRunner()
	ctx := context.Background()

	// Scaleway
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_scaleway --mode status --endpoint " + srv.URL}); res.ExitCode != 0 {
		t.Fatalf("Scaleway status failed: %+v", res)
	}
	scwBase := " --secret-key scw-key --endpoint " + srv.URL
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_scaleway --mode instance --instance-id scw-1" + scwBase}); res.ExitCode != 0 {
		t.Fatalf("Scaleway instance failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_scaleway --mode rdb --instance-id rdb-1" + scwBase}); res.ExitCode != 0 {
		t.Fatalf("Scaleway rdb failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_scaleway --mode kapsule --cluster-id kaps-1" + scwBase}); res.ExitCode != 1 {
		t.Fatalf("expected Scaleway kapsule creating WARNING, got %+v", res)
	}

	// Cloudflare
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_cloudflare --mode status --endpoint " + srv.URL}); res.ExitCode != 0 {
		t.Fatalf("Cloudflare status failed: %+v", res)
	}
	cfBase := " --api-token cf-tok --endpoint " + srv.URL
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_cloudflare --mode token" + cfBase}); res.ExitCode != 0 {
		t.Fatalf("Cloudflare token failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_cloudflare --mode zone --zone-id z1" + cfBase}); res.ExitCode != 0 {
		t.Fatalf("Cloudflare zone failed: %+v", res)
	}
	if res := r.Execute(ctx, domain.CheckRequest{CommandLine: "builtin://check_cloudflare --mode pool --account-id a1 --pool-id p1" + cfBase}); res.ExitCode != 1 {
		t.Fatalf("expected Cloudflare pool partial WARNING, got %+v", res)
	}
}

func TestCloudChecks_ForbidCustomEndpointWithAmbientEnvCredentials(t *testing.T) {
	var hits atomic.Int32
	var sawAmzSession atomic.Bool
	spy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Amz-Security-Token") != "" {
			sawAmzSession.Store(true)
		}
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{}`)
	}))
	defer spy.Close()

	credDir := t.TempDir()
	saFile := filepath.Join(credDir, "sa.json")
	saJSON, _ := json.Marshal(map[string]string{
		"client_email": "ambient@p1.iam.gserviceaccount.com",
		"private_key":  testRSAKeyPEM(t),
		"token_uri":    spy.URL + "/token",
		"project_id":   "p1",
	})
	if err := os.WriteFile(saFile, saJSON, 0o600); err != nil {
		t.Fatal(err)
	}

	// Populate Poller ambient OS environment secrets for every provider.
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAAMBIENTKEY123456")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "ambient-aws-secret")
	t.Setenv("AWS_SESSION_TOKEN", "ambient-aws-session")
	t.Setenv("AZURE_ACCESS_TOKEN", "ambient-azure-token")
	t.Setenv("AZURE_TENANT_ID", "ambient-tenant")
	t.Setenv("AZURE_CLIENT_ID", "ambient-client")
	t.Setenv("AZURE_CLIENT_SECRET", "ambient-secret")
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "ambient-gcp-token")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)
	t.Setenv("OVH_BEARER_TOKEN", "ambient-ovh-bearer")
	t.Setenv("OVH_APPLICATION_KEY", "ambient-ovh-ak")
	t.Setenv("OVH_APPLICATION_SECRET", "ambient-ovh-as")
	t.Setenv("OVH_CONSUMER_KEY", "ambient-ovh-ck")
	t.Setenv("SCW_SECRET_KEY", "ambient-scw-secret")
	t.Setenv("CLOUDFLARE_API_TOKEN", "ambient-cf-token")

	r := loopbackRunner()
	r.SetCredentialsDir(credDir)
	ctx := context.Background()

	cmds := []string{
		"builtin://check_aws --mode sts --endpoint " + spy.URL,
		"builtin://check_aws --mode sts --access-key explicit-ak --endpoint " + spy.URL,
		"builtin://check_azure --mode resource-health --resource-id sub/1 --endpoint " + spy.URL,
		"builtin://check_azure --mode resource-health --resource-id sub/1 --tenant-id t --client-id c --auth-endpoint " + spy.URL,
		"builtin://check_gcp --mode gcs --bucket b --endpoint " + spy.URL,
		"builtin://check_gcp --mode gcs --bucket b --token-url " + spy.URL + "/token",
		"builtin://check_ovh --mode me --endpoint " + spy.URL,
		"builtin://check_ovh --mode me --app-key explicit-ak --endpoint " + spy.URL,
		"builtin://check_scaleway --mode instance --instance-id i1 --endpoint " + spy.URL,
		"builtin://check_cloudflare --mode token --endpoint " + spy.URL,
	}
	for _, cmd := range cmds {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode != 3 || !strings.Contains(strings.ToLower(res.Output), "ambient") {
			t.Fatalf("expected ambient credential exfiltration blocked (exit 3) for %q, got %+v", cmd, res)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("ambient credentials triggered %d HTTP requests to custom endpoint (want 0)", hits.Load())
	}

	// Explicit AWS keys with custom endpoint must NOT inherit ambient AWS_SESSION_TOKEN.
	resExplicit := r.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_aws --mode s3 --bucket b --access-key AKEXPLICIT --secret-key SKEXPLICIT --endpoint " + spy.URL,
	})
	if resExplicit.ExitCode != 0 {
		t.Fatalf("expected explicit AWS creds to custom loopback endpoint to succeed, got %+v", resExplicit)
	}
	if sawAmzSession.Load() {
		t.Fatal("explicit AWS check leaked ambient AWS_SESSION_TOKEN to custom endpoint")
	}

	// Hostname injection via --region or S3 --bucket must also be rejected before any HTTP call.
	for _, badCmd := range []string{
		"builtin://check_aws --mode sts --region evil.example.com/",
		"builtin://check_aws --mode sts --region us-east-1@evil.example.com",
		"builtin://check_aws --mode s3 --bucket evil.example.com/",
		"builtin://check_aws --mode s3 --bucket a..b",
	} {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: badCmd})
		if res.ExitCode != 3 {
			t.Fatalf("expected invalid AWS region/bucket rejected (exit 3) for %q, got %+v", badCmd, res)
		}
	}
}

func TestCheckGCP_CredentialsDirConfinementAndTokenURIValidation(t *testing.T) {
	pemKey := testRSAKeyPEM(t)
	credDir := t.TempDir()
	outsideDir := t.TempDir()

	writeSA := func(path, tokenURI string) {
		t.Helper()
		b, err := json.Marshal(map[string]string{
			"client_email": "sa@p1.iam.gserviceaccount.com",
			"private_key":  pemKey,
			"token_uri":    tokenURI,
			"project_id":   "p1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	outsideFile := filepath.Join(outsideDir, "outside.json")
	writeSA(outsideFile, "https://oauth2.googleapis.com/token")

	goodFile := filepath.Join(credDir, "sa.json")
	writeSA(goodFile, "https://oauth2.googleapis.com/token")

	evilTokenURIFile := filepath.Join(credDir, "evil_uri.json")
	writeSA(evilTokenURIFile, "https://evil.example.com/token")

	httpGoogleURIFile := filepath.Join(credDir, "http_google.json")
	writeSA(httpGoogleURIFile, "http://oauth2.googleapis.com/token")

	imdsURIFile := filepath.Join(credDir, "imds_uri.json")
	writeSA(imdsURIFile, "http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token")

	ctx := context.Background()

	// 1. Fail closed when CredentialsDir is empty.
	rNoDir := loopbackRunner()
	resNoDir := rNoDir.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_gcp --mode gcs --bucket b --credentials-file " + filepath.ToSlash(goodFile),
	})
	if resNoDir.ExitCode != 3 || !strings.Contains(resNoDir.Output, "CredentialsDir") {
		t.Fatalf("expected fail-closed CredentialsDir error, got %+v", resNoDir)
	}

	// 2. Reject path traversal and outside absolute paths when CredentialsDir is set.
	r := loopbackRunner()
	r.SetCredentialsDir(credDir)
	for _, badPath := range []string{
		"../outside.json",
		filepath.ToSlash(outsideFile),
		"../../etc/passwd",
	} {
		res := r.Execute(ctx, domain.CheckRequest{
			CommandLine: "builtin://check_gcp --mode gcs --bucket b --credentials-file " + badPath,
		})
		if res.ExitCode != 3 || !strings.Contains(res.Output, "escapes CredentialsDir") {
			t.Fatalf("expected path escape rejected for %q, got %+v", badPath, res)
		}
	}

	// 3. Symlink inside CredentialsDir pointing outside MUST fail closed via os.OpenRoot.
	escapeLink := filepath.Join(credDir, "escape_link.json")
	if err := os.Symlink(outsideFile, escapeLink); err == nil {
		resLink := r.Execute(ctx, domain.CheckRequest{
			CommandLine: "builtin://check_gcp --mode gcs --bucket b --credentials-file escape_link.json",
		})
		if resLink.ExitCode != 3 {
			t.Fatalf("expected symlink escape rejected by os.OpenRoot, got %+v", resLink)
		}
	}

	// 4. Untrusted or non-HTTPS token_uri inside SA JSON MUST be blocked with exit 2 before any HTTP call.
	for _, badSA := range []string{"evil_uri.json", "http_google.json", "imds_uri.json"} {
		res := r.Execute(ctx, domain.CheckRequest{
			CommandLine: "builtin://check_gcp --mode gcs --bucket b --credentials-file " + badSA,
		})
		if res.ExitCode != 2 || !strings.Contains(strings.ToLower(res.Output), "blocked") {
			t.Fatalf("expected untrusted token_uri in %s blocked (exit 2), got %+v", badSA, res)
		}
	}

	// 5. Valid relative path inside CredentialsDir works cleanly with loopback test server.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "rel-tok", "expires_in": 3600})
			return
		}
		_, _ = fmt.Fprint(w, `{"name":"my-b"}`)
	}))
	defer srv.Close()

	resOK := r.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_gcp --mode gcs --bucket my-b --credentials-file sa.json --token-url " + srv.URL + "/token --endpoint " + srv.URL,
	})
	if resOK.ExitCode != 0 {
		t.Fatalf("expected relative path sa.json inside CredentialsDir to succeed, got %+v", resOK)
	}
}

func TestCloudChecks_DisableRedirectsAndRequireHTTPSOnNonLoopback(t *testing.T) {
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"server":{"name":"app","state":"running"},"success":true,"result":{"status":"active"}}`)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer redirSrv.Close()

	r := loopbackRunner()
	ctx := context.Background()

	// Cloud probes MUST NOT follow redirects (so credentials are never forwarded).
	for _, cmd := range []string{
		"builtin://check_aws --mode sts --access-key ak --secret-key sk --endpoint " + redirSrv.URL,
		"builtin://check_azure --mode resource-health --resource-id sub/1 --access-token tok --endpoint " + redirSrv.URL,
		"builtin://check_gcp --mode gcs --bucket b --access-token tok --endpoint " + redirSrv.URL,
		"builtin://check_ovh --mode me --bearer-token tok --endpoint " + redirSrv.URL,
		"builtin://check_scaleway --mode instance --instance-id i1 --secret-key sk --endpoint " + redirSrv.URL,
		"builtin://check_cloudflare --mode token --api-token tok --endpoint " + redirSrv.URL,
	} {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode == 0 {
			t.Fatalf("expected redirect refused (non-0 exit) for %q, got %+v", cmd, res)
		}
	}
	if targetHits.Load() != 0 {
		t.Fatalf("cloud probes followed redirect %d times (expected 0)", targetHits.Load())
	}

	// Non-loopback plain HTTP cloud endpoints MUST be rejected even when AllowLoopback=true.
	for _, cmd := range []string{
		"builtin://check_aws --mode sts --access-key ak --secret-key sk --endpoint http://10.0.0.1",
		"builtin://check_scaleway --mode instance --instance-id i1 --secret-key sk --endpoint http://example.com",
		"builtin://check_cloudflare --mode token --api-token tok --endpoint http://10.20.30.40",
	} {
		res := r.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
		if res.ExitCode != 2 || !strings.Contains(strings.ToLower(res.Output), "https required") {
			t.Fatalf("expected non-loopback plain HTTP rejected for %q, got %+v", cmd, res)
		}
	}
}

func TestCloudCaches_PerEnvIsolationSingleflightAndLRU(t *testing.T) {
	// 1. Separate HybridRunners do NOT share token caches or OVH clock offset caches.
	var azureCalls atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token"):
			if azureCalls.Add(1) == 1 {
				<-gate
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "sf-tok", "expires_in": 3600})
		case r.URL.Path == "/auth/time":
			_, _ = fmt.Fprint(w, "1780315242")
		default:
			_, _ = fmt.Fprint(w, `{"properties":{"availabilityState":"Available","summary":"OK"}}`)
		}
	}))
	defer srv.Close()

	r1 := loopbackRunner()
	r2 := loopbackRunner()
	ctx := context.Background()
	cmd := "builtin://check_azure --mode resource-health --resource-id sub/1 --tenant-id t1 --client-id c1 --client-secret s1 --endpoint " + srv.URL + " --auth-endpoint " + srv.URL

	// Launch 6 concurrent requests on r1 -> singleflight collapses them into 1 token call.
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := r1.Execute(ctx, domain.CheckRequest{CommandLine: cmd})
			if res.ExitCode != 0 {
				t.Errorf("concurrent azure check failed: %+v", res)
			}
		}()
	}
	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()
	if got := azureCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 6 concurrent token refreshes into 1 call, got %d", got)
	}

	// r2 has its own independent PluginEnv cache -> triggers a 2nd token call (no package global!).
	if res := r2.Execute(ctx, domain.CheckRequest{CommandLine: cmd}); res.ExitCode != 0 {
		t.Fatalf("r2 azure check failed: %+v", res)
	}
	if got := azureCalls.Load(); got != 2 {
		t.Fatalf("expected isolated r2 cache to perform its own token call (total 2), got %d", got)
	}

	// 2. Zero-value PluginEnv{} works cleanly without panicking.
	zeroEnv := PluginEnv{
		Policy: netguard.Policy{AllowLoopback: true},
	}
	if code, out := checkAzure(ctx, zeroEnv, []string{
		"--mode", "resource-health", "--resource-id", "sub/1",
		"--access-token", "direct", "--endpoint", srv.URL,
	}); code != 0 {
		t.Fatalf("zero-value PluginEnv checkAzure failed: %d %q", code, out)
	}

	// 3. OVH clock offset cache enforces bounded LRU eviction.
	ovhCache := newOVHClockCache(2)
	t0 := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ovhCache.set("https://a", 1, t0.Add(time.Hour))
	ovhCache.set("https://b", 2, t0.Add(time.Hour))
	// Touch "https://a" so "https://b" becomes LRU.
	if d, ok := ovhCache.get("https://a", t0); !ok || d != 1 {
		t.Fatalf("expected cache hit for a=1, got %d %v", d, ok)
	}
	ovhCache.set("https://c", 3, t0.Add(time.Hour))
	if _, ok := ovhCache.get("https://b", t0); ok {
		t.Fatal("expected LRU entry b to be evicted")
	}
	if d, ok := ovhCache.get("https://a", t0); !ok || d != 1 {
		t.Fatalf("expected recently used entry a to remain cached, got %d %v", d, ok)
	}
	if d, ok := ovhCache.get("https://c", t0); !ok || d != 3 {
		t.Fatalf("expected new entry c to be cached, got %d %v", d, ok)
	}

	// 4. Parsed GCP SA credential cache caches by (path, mtime, size) and reloads on file update.
	credDir := t.TempDir()
	saPath := filepath.Join(credDir, "cached_sa.json")
	writeSAEmail := func(email string) {
		b, _ := json.Marshal(map[string]string{
			"client_email": email,
			"private_key":  testRSAKeyPEM(t),
			"project_id":   "proj-a",
		})
		if err := os.WriteFile(saPath, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSAEmail("first@p.iam.gserviceaccount.com")
	pEnv := newPluginEnvWithState(netguard.MonitoringPolicy(), nil, credDir, nil)
	first, err := loadGCPServiceAccount(pEnv, "cached_sa.json")
	if err != nil || first.privKey == nil {
		t.Fatalf("first loadGCPServiceAccount failed: %v", err)
	}
	second, err := loadGCPServiceAccount(pEnv, "cached_sa.json")
	if err != nil || second.privKey != first.privKey {
		t.Fatalf("expected cached *rsa.PrivateKey pointer reuse on unchanged file")
	}
	// Update file with different email/length and bumped mtime -> cache invalidates automatically.
	writeSAEmail("second-rotated-email@p.iam.gserviceaccount.com")
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(saPath, future, future)
	third, err := loadGCPServiceAccount(pEnv, "cached_sa.json")
	if err != nil || third.sa.ClientEmail != "second-rotated-email@p.iam.gserviceaccount.com" || third.privKey == first.privKey {
		t.Fatalf("expected cache reload after file mtime/size change, got email=%q err=%v", third.sa.ClientEmail, err)
	}
}
