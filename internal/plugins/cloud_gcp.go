// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/netguard"
)

const (
	gcpMaxCredFileBytes = 256 << 10
	gcpStatusURL        = "https://status.cloud.google.com/incidents.json"
	gcpReachableURL     = "https://www.googleapis.com/oauth2/v3/certs"
	gcpMaxPoints        = 1000
)

// The narrowest OAuth2 scope each API accepts. cloud-platform.read-only is not one of them, except
// for Cloud Storage. Cloud SQL has no read-only scope: the IAM role of the account sets the limit.
var gcpScopes = map[string]string{
	"monitoring": "https://www.googleapis.com/auth/monitoring.read",
	"gce":        "https://www.googleapis.com/auth/compute.readonly",
	"cloudsql":   "https://www.googleapis.com/auth/sqlservice.admin",
	"gcs":        "https://www.googleapis.com/auth/devstorage.read_only",
}

// States published by the Google Cloud API schemas. A state missing from a table is CRITICAL.
var (
	gcpInstanceStates = map[string]int{
		"running": 0,
		"pending": 1, "provisioning": 1, "staging": 1, "repairing": 1, "suspending": 1, "stopping": 1, "pending_stop": 1, "deprovisioning": 1,
	}
	gcpDatabaseStates = map[string]int{
		"runnable":       0,
		"pending_create": 1, "pending_delete": 1, "maintenance": 1, "online_maintenance": 1,
		"sql_instance_state_unspecified": 3,
	}
)

type gcpServiceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
	ProjectID   string `json:"project_id"`
}

func isTrustedGCPTokenHost(host string) bool {
	switch strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), ".")) {
	case "oauth2.googleapis.com", "www.googleapis.com", "accounts.google.com":
		return true
	default:
		return false
	}
}

func validateGCPTokenURL(policy netguard.Policy, rawURL string, usedAmbientCreds bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.User != nil {
		return "", &cloudTransportError{err: fmt.Errorf("%w: invalid GCP token URL %q", netguard.ErrBlockedAddress, sanitizeTargetURL(rawURL))}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if isTrustedGCPTokenHost(host) {
		if !strings.EqualFold(u.Scheme, "https") {
			return "", &cloudTransportError{err: fmt.Errorf("%w: GCP token URL must use https", netguard.ErrBlockedAddress)}
		}
		if _, err := validateCloudURL(policy, u.String()); err != nil {
			return "", &cloudTransportError{err: err}
		}
		return u.String(), nil
	}
	if policy.AllowLoopback && !usedAmbientCreds && isLoopbackHost(host) {
		if _, err := validateCloudURL(policy, u.String()); err != nil {
			return "", &cloudTransportError{err: err}
		}
		return u.String(), nil
	}
	return "", &cloudTransportError{err: fmt.Errorf("%w: untrusted GCP token host %q", netguard.ErrBlockedAddress, host)}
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

func signGCPJWT(parsed parsedGCPServiceAccount, tokenURL, scope string, now time.Time) (string, error) {
	if parsed.privKey == nil {
		return "", fmt.Errorf("missing parsed RSA private key")
	}
	hdrJSON, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", fmt.Errorf("marshal JWT header: %w", err)
	}
	claimsJSON, err := json.Marshal(map[string]any{
		"iss":   parsed.sa.ClientEmail,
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
	sig, err := rsa.SignPKCS1v15(rand.Reader, parsed.privKey, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func resolveConfinedCredRelPath(credsDir, credFile string) (evalDir, rel string, err error) {
	dir := strings.TrimSpace(credsDir)
	if dir == "" {
		return "", "", fmt.Errorf("credentials-file disabled: CredentialsDir is not configured")
	}
	cf := strings.TrimSpace(credFile)
	if cf == "" || strings.ContainsRune(cf, 0) {
		return "", "", fmt.Errorf("invalid credentials file path")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", fmt.Errorf("invalid CredentialsDir: %w", err)
	}
	evalDir, err = filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", "", fmt.Errorf("invalid CredentialsDir: %w", err)
	}

	if filepath.IsAbs(cf) {
		cleanCF := filepath.Clean(cf)
		if isWithinDir(evalDir, cleanCF) {
			rel, err = filepath.Rel(evalDir, cleanCF)
		} else if isWithinDir(absDir, cleanCF) {
			rel, err = filepath.Rel(absDir, cleanCF)
		} else {
			return "", "", fmt.Errorf("credentials file path escapes CredentialsDir")
		}
		if err != nil {
			return "", "", fmt.Errorf("credentials file path escapes CredentialsDir")
		}
	} else {
		rel = filepath.Clean(cf)
	}
	if rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("credentials file path escapes CredentialsDir")
	}
	return evalDir, rel, nil
}

func loadGCPServiceAccount(env PluginEnv, credFile string) (parsedGCPServiceAccount, error) {
	evalDir, rel, err := resolveConfinedCredRelPath(env.CredentialsDir, credFile)
	if err != nil {
		return parsedGCPServiceAccount{}, err
	}

	root, err := os.OpenRoot(evalDir)
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("open credentials root: %w", err)
	}
	defer func() { _ = root.Close() }()

	statInfo, err := root.Stat(rel)
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("stat credentials file: %w", err)
	}
	if !statInfo.Mode().IsRegular() {
		return parsedGCPServiceAccount{}, fmt.Errorf("credentials path is not a regular file")
	}
	if statInfo.Size() > gcpMaxCredFileBytes {
		return parsedGCPServiceAccount{}, fmt.Errorf("credentials file exceeds %d bytes", gcpMaxCredFileBytes)
	}

	cache := env.cloudCacheOrInit()
	canonPath := filepath.Join(evalDir, rel)
	statKey := gcpCredCacheKey{
		path:        canonPath,
		modTimeNano: statInfo.ModTime().UnixNano(),
		size:        statInfo.Size(),
	}
	if cached, ok := cache.gcpCreds.get(statKey); ok {
		return cached, nil
	}

	f, err := root.Open(rel)
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("open credentials file: %w", err)
	}
	defer func() { _ = f.Close() }()

	openInfo, err := f.Stat()
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("stat open credentials file: %w", err)
	}
	if !openInfo.Mode().IsRegular() {
		return parsedGCPServiceAccount{}, fmt.Errorf("credentials path is not a regular file")
	}

	data, err := io.ReadAll(io.LimitReader(f, gcpMaxCredFileBytes+1))
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("read credentials file: %w", err)
	}
	if len(data) > gcpMaxCredFileBytes {
		return parsedGCPServiceAccount{}, fmt.Errorf("credentials file exceeds %d bytes", gcpMaxCredFileBytes)
	}
	var sa gcpServiceAccount
	if err := json.Unmarshal(data, &sa); err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("parse credentials JSON: %w", err)
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return parsedGCPServiceAccount{}, fmt.Errorf("credentials missing client_email or private_key")
	}
	privKey, err := parseRSAPrivateKeyPEM(sa.PrivateKey)
	if err != nil {
		return parsedGCPServiceAccount{}, fmt.Errorf("parse credentials private key: %w", err)
	}
	keySum := sha256.Sum256([]byte(sa.PrivateKey))
	parsed := parsedGCPServiceAccount{
		sa:             sa,
		privKey:        privKey,
		keyFingerprint: hex.EncodeToString(keySum[:]),
	}
	actualKey := gcpCredCacheKey{
		path:        canonPath,
		modTimeNano: openInfo.ModTime().UnixNano(),
		size:        openInfo.Size(),
	}
	cache.gcpCreds.put(actualKey, parsed)
	return parsed, nil
}

func resolveGCPBearerToken(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	directTok, credFile, tokenURLOverride, scope string,
	customEndpoint bool,
) (token string, projectFromSA string, err error) {
	customTokenURL := strings.TrimSpace(tokenURLOverride) != ""

	if tok := strings.TrimSpace(directTok); tok != "" {
		return tok, "", nil
	}

	var (
		cf      string
		fromEnv bool
	)
	if explicitCF := strings.TrimSpace(credFile); explicitCF != "" {
		cf = explicitCF
	} else if tok, tokFromEnv := envFallbackWithSource("", "GOOGLE_OAUTH_ACCESS_TOKEN"); tok != "" {
		if tokFromEnv && (customEndpoint || customTokenURL) {
			return "", "", fmt.Errorf("custom --endpoint/--token-url forbidden when using ambient environment credentials")
		}
		return tok, "", nil
	} else if envCF, cfFromEnv := envFallbackWithSource("", "GOOGLE_APPLICATION_CREDENTIALS"); envCF != "" {
		cf = envCF
		fromEnv = cfFromEnv
	}

	if cf == "" {
		return "", "", fmt.Errorf("requires --access-token or --credentials-file (or GOOGLE_APPLICATION_CREDENTIALS)")
	}
	if fromEnv && (customEndpoint || customTokenURL) {
		return "", "", fmt.Errorf("custom --endpoint/--token-url forbidden when using ambient environment credentials")
	}

	parsed, err := loadGCPServiceAccount(env, cf)
	if err != nil {
		return "", "", err
	}

	rawTokURL := strings.TrimSpace(tokenURLOverride)
	if rawTokURL == "" {
		rawTokURL = strings.TrimSpace(parsed.sa.TokenURI)
	}
	if rawTokURL == "" {
		rawTokURL = "https://oauth2.googleapis.com/token"
	}
	tokURL, err := validateGCPTokenURL(env.Policy, rawTokURL, fromEnv)
	if err != nil {
		return "", "", err
	}

	cache := env.cloudCacheOrInit()
	now := env.clockOrReal().Now().UTC()
	cacheKey := tokenCacheKey("gcp", tokURL, scope, parsed.sa.ClientEmail, parsed.keyFingerprint)
	if cached, ok := cache.gcpTokens.get(cacheKey, now); ok {
		return cached, parsed.sa.ProjectID, nil
	}

	sfKey := cacheKey + ":" + strconv.FormatBool(insecure)
	tok, err := singleflightString(ctx, &cache.tokenSF, sfKey, func(sfCtx context.Context) (string, error) {
		reqNow := env.clockOrReal().Now().UTC()
		if cached, ok := cache.gcpTokens.get(cacheKey, reqNow); ok {
			return cached, nil
		}
		assertion, signErr := signGCPJWT(parsed, tokURL, scope, reqNow)
		if signErr != nil {
			return "", fmt.Errorf("sign JWT: %w", signErr)
		}
		form := url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
			"assertion":  {assertion},
		}.Encode()
		code, _, body, _, reqErr := doCloudRequest(sfCtx, env, insecure, http.MethodPost, tokURL, map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Accept":       "application/json",
		}, []byte(form))
		if reqErr != nil {
			return "", fmt.Errorf("token exchange: %w", reqErr)
		}
		if code != http.StatusOK {
			return "", fmt.Errorf("token endpoint HTTP %d: %s", code, shortHTTPBodyMsg(body))
		}
		var tokResp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
		}
		if uErr := json.Unmarshal(body, &tokResp); uErr != nil || tokResp.AccessToken == "" {
			return "", fmt.Errorf("token response missing access_token")
		}
		if tokResp.ExpiresIn <= 0 {
			tokResp.ExpiresIn = 3600
		}
		cache.gcpTokens.set(cacheKey, tokResp.AccessToken, reqNow.Add(time.Duration(tokResp.ExpiresIn)*time.Second), reqNow)
		return tokResp.AccessToken, nil
	})
	if err != nil {
		return "", "", err
	}
	return tok, parsed.sa.ProjectID, nil
}

func checkGCP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_gcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "status", "status|api|monitoring|gce|cloudsql|gcs")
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
		return probeResultf(3, "", "UNKNOWN - check_gcp args: %v", err)
	}

	api := cloudAPI{env: env, label: "GCP", insecure: *insecure}
	custom := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
	m := strings.ToLower(strings.TrimSpace(*mode))
	switch m {
	case "status":
		return gcpStatus(ctx, api, cmp.Or(custom, gcpStatusURL), *product, *region)
	case "api":
		return api.reachable(ctx, cmp.Or(custom, gcpReachableURL), "", "")
	}
	scope, ok := gcpScopes[m]
	if !ok {
		return probeResultf(3, "", "UNKNOWN - check_gcp unsupported mode %q (status|api|monitoring|gce|cloudsql|gcs)", *mode)
	}

	token, saProject, err := resolveGCPBearerToken(ctx, env, *insecure, *accessToken, *credFile, *tokenURL, scope, custom != "")
	if err != nil {
		if isCloudTransportErr(err) {
			return probeResultf(2, "", "GCP CRITICAL - auth %v", err)
		}
		return probeResultf(3, "", "UNKNOWN - check_gcp auth: %v", err)
	}
	project := cmp.Or(envFallback(*projectFlag, "GOOGLE_CLOUD_PROJECT", "GCLOUD_PROJECT"), saProject)
	hdrs := map[string]string{"Authorization": "Bearer " + token, "Accept": "application/json"}
	api.headers = func(string) map[string]string { return hdrs }

	switch m {
	case "monitoring":
		if project == "" || strings.TrimSpace(*metricType) == "" {
			return 3, "UNKNOWN - check_gcp --mode monitoring requires --project and --metric-type"
		}
		base := cmp.Or(custom, "https://monitoring.googleapis.com")
		return gcpMonitoring(ctx, api, base, project, strings.TrimSpace(*metricType), *filter, *window, *warnRaw, *critRaw)

	case "gce", "cloudsql":
		what, states := "GCE", gcpInstanceStates
		var target string
		if m == "gce" {
			if project == "" || strings.TrimSpace(*zone) == "" || strings.TrimSpace(*instance) == "" {
				return 3, "UNKNOWN - check_gcp --mode gce requires --project, --zone, and --instance"
			}
			target = fmt.Sprintf("%s/compute/v1/projects/%s/zones/%s/instances/%s", cmp.Or(custom, "https://compute.googleapis.com"),
				url.PathEscape(project), url.PathEscape(*zone), url.PathEscape(*instance))
		} else {
			if project == "" || strings.TrimSpace(*instance) == "" {
				return 3, "UNKNOWN - check_gcp --mode cloudsql requires --project and --instance"
			}
			what, states = "Cloud SQL", gcpDatabaseStates
			target = fmt.Sprintf("%s/v1/projects/%s/instances/%s", cmp.Or(custom, "https://sqladmin.googleapis.com"),
				url.PathEscape(project), url.PathEscape(*instance))
		}
		var out struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			State  string `json:"state"`
		}
		elapsedMs, fail := api.getJSON(ctx, what, target, &out)
		if fail != nil {
			return fail.code, fail.output
		}
		state := cmp.Or(out.Status, out.State)
		sev := stateSeverity(states, state)
		return probeResultf(sev, timePerf(elapsedMs), "GCP %s - %s %s status=%s", severityWord(sev), what, out.Name, state)

	default: // gcs
		if strings.TrimSpace(*bucket) == "" {
			return 3, "UNKNOWN - check_gcp --mode gcs requires --bucket"
		}
		name := *bucket
		target := cmp.Or(custom, "https://storage.googleapis.com") + "/storage/v1/b/" + url.PathEscape(*bucket)
		if obj := strings.TrimSpace(*object); obj != "" {
			name += "/" + obj
			target += "/o/" + url.PathEscape(obj)
		}
		var out json.RawMessage
		elapsedMs, fail := api.getJSON(ctx, "GCS "+name, target, &out)
		if fail != nil {
			return fail.code, fail.output
		}
		return probeResultf(0, timePerf(elapsedMs), "GCP OK - GCS %s reachable (%.1fms)", name, elapsedMs)
	}
}

func gcpStatus(ctx context.Context, api cloudAPI, target, product, region string) (int, string) {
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
	status, _, body, elapsedMs, err := doCloudRequest(ctx, api.env, api.insecure, http.MethodGet, target, map[string]string{"Accept": "application/json"}, nil)
	if err != nil {
		return probeResultf(2, "", "GCP CRITICAL - status %v", err)
	}
	if status != http.StatusOK {
		return probeResultf(3, timePerf(elapsedMs), "GCP UNKNOWN - status page HTTP %d", status)
	}
	if err := json.Unmarshal(body, &incidents); err != nil {
		return probeResultf(3, timePerf(elapsedMs), "GCP UNKNOWN - invalid status page JSON: %v", err)
	}

	prodFilter := strings.ToLower(strings.TrimSpace(product))
	regFilter := strings.ToLower(strings.TrimSpace(region))
	contains := func(s, want string) bool { return strings.Contains(strings.ToLower(s), want) }
	worst := 0
	var summaries []string
	for _, inc := range incidents {
		if strings.TrimSpace(inc.End) != "" {
			continue
		}
		if prodFilter != "" {
			matched := contains(inc.ServiceName, prodFilter) || contains(inc.ExternalDesc, prodFilter)
			for _, ap := range inc.Affected {
				matched = matched || contains(ap.Title, prodFilter)
			}
			if !matched {
				continue
			}
		}
		if regFilter != "" {
			matched := false
			for _, loc := range inc.CurrentlyAffected {
				// A global incident hits every region.
				matched = matched || contains(loc.ID, regFilter) || contains(loc.ID, "global")
			}
			if !matched {
				continue
			}
		}
		switch {
		case strings.EqualFold(inc.StatusImpact, "SERVICE_OUTAGE") || strings.EqualFold(inc.Severity, "high"):
			worst = 2
		case !strings.EqualFold(inc.StatusImpact, "SERVICE_INFORMATION"):
			worst = max(worst, 1)
		}
		name := inc.ServiceName
		if name == "" {
			name = truncateSnippet(inc.ExternalDesc, 40)
		}
		summaries = append(summaries, name)
	}
	perf := fmt.Sprintf("incidents=%d %s", len(summaries), timePerf(elapsedMs))
	if len(summaries) == 0 {
		return probeResultf(0, perf, "GCP OK - no active incident")
	}
	return probeResultf(worst, perf, "GCP %s - %d active incident(s): %s", severityWord(worst), len(summaries), joinFirst(summaries, 3))
}

type gcpTimeSeries struct {
	Metric struct {
		Labels map[string]string `json:"labels"`
	} `json:"metric"`
	Resource struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	Points []struct {
		Value struct {
			DoubleValue       *float64 `json:"doubleValue"`
			Int64Value        *string  `json:"int64Value"`
			BoolValue         *bool    `json:"boolValue"`
			DistributionValue *struct {
				Count string  `json:"count"`
				Mean  float64 `json:"mean"`
			} `json:"distributionValue"`
		} `json:"value"`
	} `json:"points"`
}

// latest returns the most recent value: the API sorts the points from the newest to the oldest.
// A distribution, such as a latency, gives its mean.
func (ts gcpTimeSeries) latest() (value float64, ok bool, err error) {
	for _, pt := range ts.Points {
		v := pt.Value
		switch {
		case v.DoubleValue != nil:
			return *v.DoubleValue, true, nil
		case v.Int64Value != nil:
			n, err := strconv.ParseFloat(strings.TrimSpace(*v.Int64Value), 64)
			return n, err == nil, err
		case v.BoolValue != nil:
			if *v.BoolValue {
				return 1, true, nil
			}
			return 0, true, nil
		case v.DistributionValue != nil:
			if n := strings.TrimSpace(v.DistributionValue.Count); n == "" || n == "0" {
				continue // no sample in this period
			}
			return v.DistributionValue.Mean, true, nil
		default:
			return 0, false, fmt.Errorf("the metric has no numeric value")
		}
	}
	return 0, false, nil
}

func (ts gcpTimeSeries) name() string {
	var parts []string
	for _, labels := range []map[string]string{ts.Resource.Labels, ts.Metric.Labels} {
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			if k != "project_id" {
				parts = append(parts, k+"="+labels[k])
			}
		}
	}
	return truncateSnippet(strings.Join(parts, " "), 120)
}

// gcpMonitoring compares the latest value of every time series that matches, and reports the worst.
func gcpMonitoring(ctx context.Context, api cloudAPI, base, project, metricType, extraFilter string, window int, warnRaw, critRaw string) (int, string) {
	now := api.env.clockOrReal().Now().UTC()
	flt := fmt.Sprintf(`metric.type="%s"`, metricType)
	if extra := strings.TrimSpace(extraFilter); extra != "" {
		flt += " AND " + extra
	}
	q := url.Values{
		"filter":             {flt},
		"interval.startTime": {now.Add(-time.Duration(max(window, 60)) * time.Second).Format(time.RFC3339)},
		"interval.endTime":   {now.Format(time.RFC3339)},
		"pageSize":           {strconv.Itoa(gcpMaxPoints)}, // counts the points, not the series
	}
	var resp struct {
		TimeSeries    []gcpTimeSeries `json:"timeSeries"`
		NextPageToken string          `json:"nextPageToken"`
	}
	elapsedMs, fail := api.getJSON(ctx, "monitoring", fmt.Sprintf("%s/v3/projects/%s/timeSeries?%s", base, url.PathEscape(project), q.Encode()), &resp)
	if fail != nil {
		return fail.code, fail.output
	}

	worst, count := -1, 0
	var val float64
	var name, wp, cp, note string
	for _, ts := range resp.TimeSeries {
		v, ok, err := ts.latest()
		if err != nil {
			return probeResultf(3, timePerf(elapsedMs), "GCP UNKNOWN - %s: %v", metricType, err)
		}
		if !ok {
			continue
		}
		code, warnPerf, critPerf, wl, cl, err := evalNumericRanges(v, warnRaw, critRaw)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_gcp %v", err)
		}
		count++
		if code > worst {
			worst, val, name, wp, cp, note = code, v, ts.name(), warnPerf, critPerf, thresholdNote(code, wl, cl)
		}
	}
	if count == 0 {
		return probeResultf(3, timePerf(elapsedMs), "GCP UNKNOWN - %s returned no point", metricType)
	}
	if resp.NextPageToken != "" && worst < 2 {
		return probeResultf(3, timePerf(elapsedMs), "GCP UNKNOWN - %s matches too many time series: narrow --filter or shorten --window", metricType)
	}
	text := fmt.Sprintf("%s=%s%s", metricType, formatNumber(val), note)
	if name != "" {
		text += " [" + name + "]"
	}
	if count > 1 {
		text += fmt.Sprintf(", worst of %d time series", count)
	}
	perf := fmt.Sprintf("%s=%s;%s;%s series=%d %s", sanitizeMetricLabel(metricType), formatNumber(val), wp, cp, count, timePerf(elapsedMs))
	return probeResultf(worst, perf, "GCP %s - %s", severityWord(worst), text)
}
