// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	gcpMaxCredFileBytes = 256 << 10
	gcpDefaultScope     = "https://www.googleapis.com/auth/cloud-platform.read-only"
	gcpStatusURL        = "https://status.cloud.google.com/incidents.json"
)

var gcpTokenCache = newOAuthTokenCache()

type gcpServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
	ProjectID   string `json:"project_id"`
}

func parseRSAPrivateKeyPEM(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, fmt.Errorf("invalid PEM private key")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("service account key is not RSA")
		}
		return rk, nil
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func signGCPJWT(sa gcpServiceAccount, tokenURL, scope string, now time.Time) (string, error) {
	priv, err := parseRSAPrivateKeyPEM(sa.PrivateKey)
	if err != nil {
		return "", err
	}
	hdrJSON, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", fmt.Errorf("marshal JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(map[string]any{
		"iss":   sa.ClientEmail,
		"scope": scope,
		"aud":   tokenURL,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("marshal JWT claims: %w", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func loadGCPServiceAccount(credFile string) (gcpServiceAccount, error) {
	f, err := os.Open(filepath.Clean(credFile)) // #nosec G304 -- user-configured GCP service account credentials path
	if err != nil {
		return gcpServiceAccount{}, fmt.Errorf("open credentials file: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, gcpMaxCredFileBytes+1))
	if err != nil {
		return gcpServiceAccount{}, fmt.Errorf("read credentials file: %w", err)
	}
	if len(data) > gcpMaxCredFileBytes {
		return gcpServiceAccount{}, fmt.Errorf("credentials file exceeds %d bytes", gcpMaxCredFileBytes)
	}
	var sa gcpServiceAccount
	if err := json.Unmarshal(data, &sa); err != nil {
		return gcpServiceAccount{}, fmt.Errorf("parse credentials JSON: %w", err)
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return gcpServiceAccount{}, fmt.Errorf("credentials missing client_email or private_key")
	}
	return sa, nil
}

func resolveGCPBearerToken(ctx context.Context, env PluginEnv, insecure bool, directTok, credFile, tokenURLOverride string) (token string, projectFromSA string, err error) {
	if tok := envFallback(directTok, "GOOGLE_OAUTH_ACCESS_TOKEN"); tok != "" {
		return tok, "", nil
	}
	cf := envFallback(credFile, "GOOGLE_APPLICATION_CREDENTIALS")
	if cf == "" {
		return "", "", fmt.Errorf("requires --access-token or --credentials-file (or GOOGLE_APPLICATION_CREDENTIALS)")
	}
	sa, err := loadGCPServiceAccount(cf)
	if err != nil {
		return "", "", err
	}
	tokURL := strings.TrimSpace(tokenURLOverride)
	if tokURL == "" {
		tokURL = strings.TrimSpace(sa.TokenURI)
	}
	if tokURL == "" {
		tokURL = "https://oauth2.googleapis.com/token"
	}
	now := env.clockOrReal().Now().UTC()
	cacheKey := tokenCacheKey("gcp", tokURL, sa.ClientEmail, sa.PrivateKey)
	if cached, ok := gcpTokenCache.get(cacheKey, now); ok {
		return cached, sa.ProjectID, nil
	}
	assertion, err := signGCPJWT(sa, tokURL, gcpDefaultScope, now)
	if err != nil {
		return "", "", fmt.Errorf("sign GCP JWT: %w", err)
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}.Encode()
	code, _, body, _, err := doCloudRequest(ctx, env, insecure, http.MethodPost, tokURL, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"Accept":       "application/json",
	}, []byte(form))
	if err != nil {
		return "", "", fmt.Errorf("GCP token exchange: %w", err)
	}
	if code != http.StatusOK {
		return "", "", fmt.Errorf("GCP token endpoint HTTP %d: %s", code, shortHTTPBodyMsg(body))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" {
		return "", "", fmt.Errorf("GCP token response missing access_token")
	}
	if tokResp.ExpiresIn <= 0 {
		tokResp.ExpiresIn = 3600
	}
	gcpTokenCache.set(cacheKey, tokResp.AccessToken, now.Add(time.Duration(tokResp.ExpiresIn)*time.Second), now)
	return tokResp.AccessToken, sa.ProjectID, nil
}

func checkGCP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_gcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|monitoring|gce|cloudsql|gcs")
	projectFlag := fs.String("project", "", "GCP project ID (env GOOGLE_CLOUD_PROJECT)")
	zone := fs.String("zone", "", "GCP zone")
	region := fs.String("region", "", "GCP region filter (for status)")
	instance := fs.String("instance", "", "GCE or Cloud SQL instance name")
	bucket := fs.String("bucket", "", "GCS bucket name")
	object := fs.String("object", "", "optional GCS object name")
	metricType := fs.String("metric-type", "", "Cloud Monitoring metric type")
	filter := fs.String("filter", "", "extra Cloud Monitoring filter")
	product := fs.String("product", "", "product filter for --mode status")
	window := fs.Int("window", 600, "Cloud Monitoring lookback window in seconds")
	accessToken := fs.String("access-token", "", "OAuth2 bearer token (env GOOGLE_OAUTH_ACCESS_TOKEN)")
	credFile := fs.String("credentials-file", "", "service account JSON path (env GOOGLE_APPLICATION_CREDENTIALS)")
	endpoint := fs.String("endpoint", "", "custom API base URL (for tests/proxy)")
	tokenURL := fs.String("token-url", "", "custom OAuth2 token URL (for tests)")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_gcp args: %v", err)
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	if m == "status" {
		target := strings.TrimSpace(*endpoint)
		if target == "" {
			target = gcpStatusURL
		}
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, target, map[string]string{
			"Accept": "application/json",
		}, nil)
		if err != nil {
			return 2, fmt.Sprintf("GCP CRITICAL - status %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("GCP CRITICAL - status HTTP %d (%.1fms)", code, elapsedMs)
		}
		var incidents []struct {
			ExternalDesc string `json:"external_desc"`
			End          string `json:"end"`
			Severity     string `json:"severity"`
			StatusImpact string `json:"status_impact"`
			ServiceName  string `json:"service_name"`
			Affected     []struct {
				Title string `json:"title"`
			} `json:"affected_products"`
			CurrentlyAffected []struct {
				ID string `json:"id"`
			} `json:"currently_affected_locations"`
		}
		if err := json.Unmarshal(body, &incidents); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_gcp invalid incidents JSON: %v", err)
		}
		prodFilter := strings.ToLower(strings.TrimSpace(*product))
		regFilter := strings.ToLower(strings.TrimSpace(*region))
		active := 0
		worst := 0
		var summaries []string
		for _, inc := range incidents {
			if strings.TrimSpace(inc.End) != "" {
				continue
			}
			if prodFilter != "" {
				matched := strings.Contains(strings.ToLower(inc.ServiceName), prodFilter) || strings.Contains(strings.ToLower(inc.ExternalDesc), prodFilter)
				for _, ap := range inc.Affected {
					if strings.Contains(strings.ToLower(ap.Title), prodFilter) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			if regFilter != "" {
				matched := false
				for _, loc := range inc.CurrentlyAffected {
					if strings.Contains(strings.ToLower(loc.ID), regFilter) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			active++
			sev := 1
			if strings.EqualFold(inc.Severity, "high") || strings.EqualFold(inc.StatusImpact, "SERVICE_OUTAGE") {
				sev = 2
			}
			if sev > worst {
				worst = sev
			}
			if len(summaries) < 3 {
				name := inc.ServiceName
				if name == "" {
					name = truncateSnippet(inc.ExternalDesc, 40)
				}
				summaries = append(summaries, name)
			}
		}
		perf := fmt.Sprintf("incidents=%d time=%.2fms", active, elapsedMs)
		if active > 0 {
			return worst, fmt.Sprintf("GCP %s - %d active incident(s): %s | %s", severityWord(worst), active, strings.Join(summaries, ", "), perf)
		}
		return 0, fmt.Sprintf("GCP OK - no active incidents (%.1fms) | %s", elapsedMs, perf)
	}

	token, saProject, err := resolveGCPBearerToken(ctx, env, *insecure, *accessToken, *credFile, *tokenURL)
	if err != nil {
		if isCloudTransportErr(err) {
			return 2, fmt.Sprintf("GCP CRITICAL - auth %v", err)
		}
		return 3, fmt.Sprintf("UNKNOWN - check_gcp auth: %v", err)
	}
	project := envFallback(*projectFlag, "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT")
	if project == "" {
		project = saProject
	}
	hdrs := map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
	}
	baseFor := func(def string) string {
		if b := strings.TrimRight(strings.TrimSpace(*endpoint), "/"); b != "" {
			return b
		}
		return def
	}

	switch m {
	case "monitoring":
		if project == "" || strings.TrimSpace(*metricType) == "" {
			return 3, "UNKNOWN - check_gcp --mode monitoring requires --project and --metric-type"
		}
		now := env.clockOrReal().Now().UTC()
		flt := fmt.Sprintf(`metric.type="%s"`, strings.TrimSpace(*metricType))
		if extra := strings.TrimSpace(*filter); extra != "" {
			flt += " AND " + extra
		}
		q := url.Values{
			"filter":             {flt},
			"interval.startTime": {now.Add(-time.Duration(max(*window, 60)) * time.Second).Format(time.RFC3339)},
			"interval.endTime":   {now.Format(time.RFC3339)},
			"pageSize":           {"5"},
		}
		u := fmt.Sprintf("%s/v3/projects/%s/timeSeries?%s", baseFor("https://monitoring.googleapis.com"), url.PathEscape(project), q.Encode())
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("GCP CRITICAL - monitoring %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("GCP CRITICAL - monitoring HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var resp struct {
			TimeSeries []struct {
				Points []struct {
					Value struct {
						DoubleValue *float64 `json:"doubleValue"`
						Int64Value  string   `json:"int64Value"`
					} `json:"value"`
				} `json:"points"`
			} `json:"timeSeries"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_gcp invalid monitoring JSON: %v", err)
		}
		if len(resp.TimeSeries) == 0 || len(resp.TimeSeries[0].Points) == 0 {
			return 3, fmt.Sprintf("UNKNOWN - GCP monitoring %s returned no points | time=%.2fms", *metricType, elapsedMs)
		}
		pt := resp.TimeSeries[0].Points[0].Value
		var val float64
		if pt.DoubleValue != nil {
			val = *pt.DoubleValue
		} else if pt.Int64Value != "" {
			parsed, pErr := strconv.ParseFloat(strings.TrimSpace(pt.Int64Value), 64)
			if pErr != nil {
				return 3, fmt.Sprintf("UNKNOWN - check_gcp non-numeric int64Value %q", pt.Int64Value)
			}
			val = parsed
		}
		rc, wp, cp, wl, cl, rErr := evalNumericRanges(val, *warnRaw, *critRaw)
		if rErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_gcp %v", rErr)
		}
		ml := sanitizeMetricLabel(*metricType)
		perf := fmt.Sprintf("%s=%.2f;%s;%s time=%.2fms", ml, val, wp, cp, elapsedMs)
		if rc == 2 {
			return 2, fmt.Sprintf("GCP CRITICAL - %s=%.2f (threshold %s) | %s", *metricType, val, cl, perf)
		}
		if rc == 1 {
			return 1, fmt.Sprintf("GCP WARNING - %s=%.2f (threshold %s) | %s", *metricType, val, wl, perf)
		}
		return 0, fmt.Sprintf("GCP OK - %s=%.2f (%.1fms) | %s", *metricType, val, elapsedMs, perf)

	case "gce":
		if project == "" || strings.TrimSpace(*zone) == "" || strings.TrimSpace(*instance) == "" {
			return 3, "UNKNOWN - check_gcp --mode gce requires --project, --zone, and --instance"
		}
		u := fmt.Sprintf("%s/compute/v1/projects/%s/zones/%s/instances/%s",
			baseFor("https://compute.googleapis.com"), url.PathEscape(project), url.PathEscape(*zone), url.PathEscape(*instance))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("GCP CRITICAL - GCE %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("GCP CRITICAL - GCE HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var inst struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(body, &inst); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_gcp invalid GCE JSON: %v", err)
		}
		switch strings.ToUpper(inst.Status) {
		case "RUNNING":
			return 0, fmt.Sprintf("GCP OK - GCE %s RUNNING (%.1fms) | time=%.2fms", inst.Name, elapsedMs, elapsedMs)
		case "PROVISIONING", "STAGING", "REPAIRING", "SUSPENDING", "STOPPING":
			return 1, fmt.Sprintf("GCP WARNING - GCE %s status=%s | time=%.2fms", inst.Name, inst.Status, elapsedMs)
		default:
			return 2, fmt.Sprintf("GCP CRITICAL - GCE %s status=%s | time=%.2fms", inst.Name, inst.Status, elapsedMs)
		}

	case "cloudsql":
		if project == "" || strings.TrimSpace(*instance) == "" {
			return 3, "UNKNOWN - check_gcp --mode cloudsql requires --project and --instance"
		}
		u := fmt.Sprintf("%s/v1/projects/%s/instances/%s",
			baseFor("https://sqladmin.googleapis.com"), url.PathEscape(project), url.PathEscape(*instance))
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("GCP CRITICAL - CloudSQL %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("GCP CRITICAL - CloudSQL HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var db struct {
			Name  string `json:"name"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(body, &db); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_gcp invalid CloudSQL JSON: %v", err)
		}
		switch strings.ToUpper(db.State) {
		case "RUNNABLE":
			return 0, fmt.Sprintf("GCP OK - CloudSQL %s RUNNABLE (%.1fms) | time=%.2fms", db.Name, elapsedMs, elapsedMs)
		case "PENDING_CREATE", "MAINTENANCE", "PENDING_DELETE":
			return 1, fmt.Sprintf("GCP WARNING - CloudSQL %s state=%s | time=%.2fms", db.Name, db.State, elapsedMs)
		default:
			return 2, fmt.Sprintf("GCP CRITICAL - CloudSQL %s state=%s | time=%.2fms", db.Name, db.State, elapsedMs)
		}

	case "gcs":
		if strings.TrimSpace(*bucket) == "" {
			return 3, "UNKNOWN - check_gcp --mode gcs requires --bucket"
		}
		var u string
		if obj := strings.TrimSpace(*object); obj != "" {
			u = fmt.Sprintf("%s/storage/v1/b/%s/o/%s", baseFor("https://storage.googleapis.com"), url.PathEscape(*bucket), url.PathEscape(obj))
		} else {
			u = fmt.Sprintf("%s/storage/v1/b/%s", baseFor("https://storage.googleapis.com"), url.PathEscape(*bucket))
		}
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u, hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("GCP CRITICAL - GCS %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("GCP CRITICAL - GCS %s HTTP %d: %s | time=%.2fms", *bucket, code, shortHTTPBodyMsg(body), elapsedMs)
		}
		return 0, fmt.Sprintf("GCP OK - GCS %s reachable (%.1fms) | time=%.2fms", *bucket, elapsedMs, elapsedMs)

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_gcp unsupported mode %q (status|monitoring|gce|cloudsql|gcs)", *mode)
	}
}
