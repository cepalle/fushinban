// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func awsURIEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved || (c == '/' && !encodeSlash) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalAWSQuery(values url.Values) string {
	if len(values) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	pairs := make([]kv, 0, len(values))
	for k, vs := range values {
		ek := awsURIEncode(k, true)
		for _, v := range vs {
			pairs = append(pairs, kv{k: ek, v: awsURIEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

func signAWSv4(method string, u *url.URL, service, region, accessKey, secretKey, sessionToken string, payload []byte, now time.Time) map[string]string {
	t := now.UTC()
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")
	payloadHash := sha256HexBytes(payload)

	canonURI := u.Path
	if canonURI == "" {
		canonURI = "/"
	}
	canonURI = awsURIEncode(canonURI, false)
	canonQuery := canonicalAWSQuery(u.Query())

	host := u.Host
	headers := map[string]string{
		"Host":                 host,
		"X-Amz-Content-Sha256": payloadHash,
		"X-Amz-Date":           amzDate,
	}
	signedNames := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if sessionToken != "" {
		headers["X-Amz-Security-Token"] = sessionToken
		signedNames = append(signedNames, "x-amz-security-token")
	}
	sort.Strings(signedNames)

	var canonHeaders strings.Builder
	for _, n := range signedNames {
		val := host
		switch n {
		case "x-amz-content-sha256":
			val = payloadHash
		case "x-amz-date":
			val = amzDate
		case "x-amz-security-token":
			val = sessionToken
		}
		fmt.Fprintf(&canonHeaders, "%s:%s\n", n, strings.TrimSpace(val))
	}
	signedHeaders := strings.Join(signedNames, ";")
	canonReq := strings.Join([]string{
		strings.ToUpper(method),
		canonURI,
		canonQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256HexBytes([]byte(canonReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	sig := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))

	headers["Authorization"] = fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, sig,
	)
	return headers
}

// RDS states: https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/accessing-monitoring.html
// A state missing from the table (failed, stopped, storage-full, incompatible-*...) is CRITICAL.
var awsDatabaseStates = map[string]int{
	"available": 0, "backing-up": 0, "storage-optimization": 0,
	"configuring-enhanced-monitoring": 0, "configuring-iam-database-auth": 0, "configuring-log-exports": 0,
	"creating": 1, "maintenance": 1, "modifying": 1, "upgrading": 1, "starting": 1, "rebooting": 1, "renaming": 1,
	"moving-to-vpc": 1, "converting-to-vpc": 1, "resetting-master-credentials": 1, "delete-precheck": 1,
	"storage-config-upgrade": 1, "storage-initialization": 1,
}

// awsFailure classifies an AWS error. AWS answers HTTP 400 both to a throttled call and to an
// unknown resource: only the error code tells them apart.
func awsFailure(api cloudAPI, what string, status int, body []byte, elapsedMs float64) (int, string) {
	message := shortHTTPBodyMsg(body)
	if m := awsErrorRe.FindSubmatch(body); m != nil {
		code := string(m[1])
		message = code + ": " + truncateSnippet(string(m[2]), 160)
		if strings.Contains(code, "NotFound") {
			status = http.StatusNotFound
		}
	}
	fail := api.failure(what, status, message, elapsedMs)
	return fail.code, fail.output
}

var (
	awsErrorRe  = regexp.MustCompile(`(?s)<Code>([^<]+)</Code>\s*<Message>([^<]*)</Message>`)
	awsRegionRe = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)
	awsBucketRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,254}$`)
)

type awsQueryClient struct {
	env          PluginEnv
	api          cloudAPI
	region       string
	endpoint     string
	accessKey    string
	secretKey    string
	sessionToken string
	insecure     bool
	now          time.Time
}

func (c awsQueryClient) call(ctx context.Context, service, defaultHost string, q url.Values) (int, []byte, float64, error) {
	base := strings.TrimRight(strings.TrimSpace(c.endpoint), "/")
	if base == "" {
		base = fmt.Sprintf("https://%s", defaultHost)
	}
	u, err := url.Parse(base)
	if err != nil {
		return 0, nil, 0, err
	}
	if u.Path == "" {
		u.Path = "/"
	}
	u.RawQuery = canonicalAWSQuery(q)
	hdrs := signAWSv4(http.MethodGet, u, service, c.region, c.accessKey, c.secretKey, c.sessionToken, nil, c.now)
	code, _, body, elapsedMs, err := doCloudRequest(ctx, c.env, c.insecure, http.MethodGet, u.String(), hdrs, nil)
	return code, body, elapsedMs, err
}

func checkAWSSTS(ctx context.Context, aws awsQueryClient) (int, string) {
	q := url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}}
	code, body, elapsedMs, err := aws.call(ctx, "sts", fmt.Sprintf("sts.%s.amazonaws.com", aws.region), q)
	if err != nil {
		return probeResultf(2, "", "AWS CRITICAL - STS %v", err)
	}
	if code != http.StatusOK {
		return awsFailure(aws.api, "STS", code, body, elapsedMs)
	}
	var out struct {
		Account string `xml:"GetCallerIdentityResult>Account"`
		Arn     string `xml:"GetCallerIdentityResult>Arn"`
	}
	if err := xml.Unmarshal(body, &out); err != nil {
		return probeResultf(2, timePerf(elapsedMs), "AWS CRITICAL - STS parse error: %v", err)
	}
	return probeResultf(0, timePerf(elapsedMs), "AWS OK - STS account=%s arn=%s (%.1fms)", out.Account, out.Arn, elapsedMs)
}

func checkAWSEC2(ctx context.Context, aws awsQueryClient, instanceID string) (int, string) {
	if strings.TrimSpace(instanceID) == "" {
		return 3, "UNKNOWN - check_aws --mode ec2 requires --instance-id"
	}
	q := url.Values{
		"Action":              {"DescribeInstanceStatus"},
		"Version":             {"2016-11-15"},
		"IncludeAllInstances": {"true"},
		"InstanceId.1":        {strings.TrimSpace(instanceID)},
	}
	code, body, elapsedMs, err := aws.call(ctx, "ec2", fmt.Sprintf("ec2.%s.amazonaws.com", aws.region), q)
	if err != nil {
		return probeResultf(2, "", "AWS CRITICAL - EC2 %v", err)
	}
	if code != http.StatusOK {
		return awsFailure(aws.api, "EC2", code, body, elapsedMs)
	}
	var out struct {
		Items []struct {
			InstanceID     string `xml:"instanceId"`
			StateName      string `xml:"instanceState>name"`
			SystemStatus   string `xml:"systemStatus>status"`
			InstanceStatus string `xml:"instanceStatus>status"`
			Events         []struct {
				Code        string `xml:"code"`
				Description string `xml:"description"`
			} `xml:"eventsSet>item"`
		} `xml:"instanceStatusSet>item"`
	}
	if err := xml.Unmarshal(body, &out); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws EC2 invalid XML: %v", err)
	}
	if len(out.Items) == 0 {
		return probeResultf(2, timePerf(elapsedMs), "AWS CRITICAL - EC2 instance %s not found", instanceID)
	}
	it := out.Items[0]
	// AWS keeps listing a finished event for a week, with a [Completed] or [Canceled] prefix.
	var events []string
	for _, ev := range it.Events {
		if desc := strings.TrimSpace(ev.Description); !strings.HasPrefix(desc, "[Completed]") && !strings.HasPrefix(desc, "[Canceled]") {
			events = append(events, ev.Code)
		}
	}
	perf := fmt.Sprintf("time=%.2fms events=%d", elapsedMs, len(events))
	eventList := ""
	if len(events) > 0 {
		eventList = " (" + joinFirst(events, 3) + ")"
	}
	if !strings.EqualFold(it.StateName, "running") && !strings.EqualFold(it.StateName, "pending") {
		return probeResultf(2, perf, "AWS CRITICAL - EC2 %s state=%s", it.InstanceID, it.StateName)
	}
	if strings.EqualFold(it.SystemStatus, "impaired") || strings.EqualFold(it.InstanceStatus, "impaired") {
		return probeResultf(2, perf, "AWS CRITICAL - EC2 %s system=%s instance=%s", it.InstanceID, it.SystemStatus, it.InstanceStatus)
	}
	if !strings.EqualFold(it.SystemStatus, "ok") || !strings.EqualFold(it.InstanceStatus, "ok") || len(events) > 0 {
		return probeResultf(1, perf, "AWS WARNING - EC2 %s state=%s system=%s instance=%s events=%d%s", it.InstanceID, it.StateName, it.SystemStatus, it.InstanceStatus, len(events), eventList)
	}
	return probeResultf(0, perf, "AWS OK - EC2 %s running (system=ok, instance=ok, %.1fms)", it.InstanceID, elapsedMs)
}

func checkAWSRDS(ctx context.Context, aws awsQueryClient, dbInstance string) (int, string) {
	if strings.TrimSpace(dbInstance) == "" {
		return 3, "UNKNOWN - check_aws --mode rds requires --db-instance"
	}
	q := url.Values{
		"Action":               {"DescribeDBInstances"},
		"Version":              {"2014-10-31"},
		"DBInstanceIdentifier": {strings.TrimSpace(dbInstance)},
	}
	code, body, elapsedMs, err := aws.call(ctx, "rds", fmt.Sprintf("rds.%s.amazonaws.com", aws.region), q)
	if err != nil {
		return probeResultf(2, "", "AWS CRITICAL - RDS %v", err)
	}
	if code != http.StatusOK {
		return awsFailure(aws.api, "RDS", code, body, elapsedMs)
	}
	var out struct {
		Items []struct {
			ID               string `xml:"DBInstanceIdentifier"`
			Status           string `xml:"DBInstanceStatus"`
			MultiAZ          bool   `xml:"MultiAZ"`
			AllocatedStorage int    `xml:"AllocatedStorage"`
		} `xml:"DescribeDBInstancesResult>DBInstances>DBInstance"`
	}
	if err := xml.Unmarshal(body, &out); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws RDS invalid XML: %v", err)
	}
	if len(out.Items) == 0 {
		return probeResultf(2, timePerf(elapsedMs), "AWS CRITICAL - RDS %s not found", dbInstance)
	}
	db := out.Items[0]
	perf := fmt.Sprintf("allocated_gb=%dGB time=%.2fms", db.AllocatedStorage, elapsedMs)
	sev := stateSeverity(awsDatabaseStates, db.Status)
	return probeResultf(sev, perf, "AWS %s - RDS %s status=%s (multi_az=%t, %dGB)", severityWord(sev), db.ID, db.Status, db.MultiAZ, db.AllocatedStorage)
}

func checkAWSCloudWatch(ctx context.Context, aws awsQueryClient, namespace, metric, stat string, dims []string, period, window int, warnRaw, critRaw string) (int, string) {
	if strings.TrimSpace(metric) == "" {
		return 3, "UNKNOWN - check_aws --mode cloudwatch requires --metric"
	}
	if period <= 0 || window <= 0 {
		return 3, "UNKNOWN - check_aws --period and --window must be positive"
	}
	q := url.Values{
		"Action":       {"GetMetricStatistics"},
		"Version":      {"2010-08-01"},
		"Namespace":    {strings.TrimSpace(namespace)},
		"MetricName":   {strings.TrimSpace(metric)},
		"StartTime":    {aws.now.Add(-time.Duration(window) * time.Second).Format(time.RFC3339)},
		"EndTime":      {aws.now.Format(time.RFC3339)},
		"Period":       {strconv.Itoa(period)},
		"Statistics.1": {strings.TrimSpace(stat)},
	}
	for i, d := range dims {
		dn, dv, ok := strings.Cut(d, "=")
		if !ok || strings.TrimSpace(dn) == "" {
			return 3, "UNKNOWN - check_aws invalid --dimension (expected Name=Value)"
		}
		q.Set(fmt.Sprintf("Dimensions.member.%d.Name", i+1), strings.TrimSpace(dn))
		q.Set(fmt.Sprintf("Dimensions.member.%d.Value", i+1), strings.TrimSpace(dv))
	}
	code, body, elapsedMs, err := aws.call(ctx, "monitoring", fmt.Sprintf("monitoring.%s.amazonaws.com", aws.region), q)
	if err != nil {
		return probeResultf(2, "", "AWS CRITICAL - CloudWatch %v", err)
	}
	if code != http.StatusOK {
		return awsFailure(aws.api, "CloudWatch", code, body, elapsedMs)
	}
	var out struct {
		Points []struct {
			Timestamp   string  `xml:"Timestamp"`
			Average     float64 `xml:"Average"`
			Maximum     float64 `xml:"Maximum"`
			Minimum     float64 `xml:"Minimum"`
			Sum         float64 `xml:"Sum"`
			SampleCount float64 `xml:"SampleCount"`
			Unit        string  `xml:"Unit"`
		} `xml:"GetMetricStatisticsResult>Datapoints>member"`
	}
	if err := xml.Unmarshal(body, &out); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws CloudWatch invalid XML: %v", err)
	}
	if len(out.Points) == 0 {
		return probeResultf(3, timePerf(elapsedMs), "UNKNOWN - AWS CloudWatch %s/%s returned no datapoints", namespace, metric)
	}
	latest := out.Points[0]
	var latestTime time.Time
	for _, p := range out.Points {
		if pt, err := time.Parse(time.RFC3339, p.Timestamp); err == nil && pt.After(latestTime) {
			latest = p
			latestTime = pt
		}
	}
	var val float64
	switch strings.ToLower(strings.TrimSpace(stat)) {
	case "maximum":
		val = latest.Maximum
	case "minimum":
		val = latest.Minimum
	case "sum":
		val = latest.Sum
	case "samplecount":
		val = latest.SampleCount
	default:
		val = latest.Average
	}
	rc, wp, cp, wl, cl, rErr := evalNumericRanges(val, warnRaw, critRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws %v", rErr)
	}
	ml := sanitizeMetricLabel(metric)
	perf := fmt.Sprintf("%s=%.2f;%s;%s time=%.2fms", ml, val, wp, cp, elapsedMs)
	if rc == 2 {
		return probeResultf(2, perf, "AWS CRITICAL - %s/%s %s=%.2f (threshold %s)", namespace, metric, stat, val, cl)
	}
	if rc == 1 {
		return probeResultf(1, perf, "AWS WARNING - %s/%s %s=%.2f (threshold %s)", namespace, metric, stat, val, wl)
	}
	return probeResultf(0, perf, "AWS OK - %s/%s %s=%.2f %s", namespace, metric, stat, val, latest.Unit)
}

func checkAWSS3(ctx context.Context, aws awsQueryClient, bucket, key string) (int, string) {
	bName := strings.TrimSpace(bucket)
	if bName == "" {
		return 3, "UNKNOWN - check_aws --mode s3 requires --bucket"
	}
	base := strings.TrimRight(strings.TrimSpace(aws.endpoint), "/")
	var target string
	if base != "" {
		target = base + "/" + awsURIEncode(bName, true)
	} else {
		if !awsBucketRe.MatchString(bName) || strings.Contains(bName, "..") {
			return probeResultf(3, "", "UNKNOWN - check_aws invalid S3 --bucket %q", bName)
		}
		target = fmt.Sprintf("https://%s.s3.%s.amazonaws.com/", bName, aws.region)
	}
	objKey := strings.TrimPrefix(strings.TrimSpace(key), "/")
	if objKey != "" {
		target = strings.TrimRight(target, "/") + "/" + awsURIEncode(objKey, false)
	}
	u, err := url.Parse(target)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws invalid S3 URL: %v", err)
	}
	hdrs := signAWSv4(http.MethodHead, u, "s3", aws.region, aws.accessKey, aws.secretKey, aws.sessionToken, nil, aws.now)
	code, _, _, elapsedMs, err := doCloudRequest(ctx, aws.env, aws.insecure, http.MethodHead, u.String(), hdrs, nil)
	if err != nil {
		return probeResultf(2, "", "AWS CRITICAL - S3 %v", err)
	}
	if code != http.StatusOK {
		// A HEAD answer has no body: the HTTP status is all there is to explain the refusal.
		fail := aws.api.failure("S3 "+bName, code, http.StatusText(code), elapsedMs)
		return fail.code, fail.output
	}
	return probeResultf(0, timePerf(elapsedMs), "AWS OK - S3 %s reachable (HTTP %d, %.1fms)", bName, code, elapsedMs)
}

func checkAWS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_aws")
	mode := fs.String("mode", "sts", "sts|ec2|rds|cloudwatch|s3")
	regionFlag := fs.String("region", "", "AWS region (env AWS_REGION / AWS_DEFAULT_REGION, default us-east-1)")
	accessKeyFlag := fs.String("access-key", "", "AWS access key ID (env AWS_ACCESS_KEY_ID)")
	secretKeyFlag := fs.String("secret-key", "", "AWS secret access key (env AWS_SECRET_ACCESS_KEY)")
	sessionTokFlag := fs.String("session-token", "", "AWS session token (env AWS_SESSION_TOKEN)")
	endpoint := fs.String("endpoint", "", "custom endpoint URL (for LocalStack/S3-compatible/tests)")
	instanceID := fs.String("instance-id", "", "EC2 instance ID")
	dbInstance := fs.String("db-instance", "", "RDS DB instance identifier")
	bucket := fs.String("bucket", "", "S3 bucket name")
	key := fs.String("key", "", "optional S3 object key")
	namespace := fs.String("namespace", "AWS/EC2", "CloudWatch namespace")
	metric := fs.String("metric", "", "CloudWatch metric name")
	stat := fs.String("stat", "Average", "CloudWatch statistic (Average|Maximum|Minimum|Sum|SampleCount)")
	var dims multiStringFlag
	fs.Var(&dims, "dimension", "CloudWatch dimension Name=Value (repeatable)")
	period := fs.Int("period", 300, "CloudWatch period in seconds")
	window := fs.Int("window", 900, "CloudWatch lookback window in seconds")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_aws args: %v", err)
	}

	region := envFallback(*regionFlag, "AWS_REGION", "AWS_DEFAULT_REGION")
	if region == "" {
		region = "us-east-1"
	}
	if !awsRegionRe.MatchString(region) {
		return probeResultf(3, "", "UNKNOWN - check_aws invalid --region %q", region)
	}
	accessKey, akFromEnv := envFallbackWithSource(*accessKeyFlag, "AWS_ACCESS_KEY_ID")
	secretKey, skFromEnv := envFallbackWithSource(*secretKeyFlag, "AWS_SECRET_ACCESS_KEY")
	var sessionToken string
	var stFromEnv bool
	if explicitST := strings.TrimSpace(*sessionTokFlag); explicitST != "" {
		sessionToken = explicitST
	} else if akFromEnv || skFromEnv {
		// Never combine ambient AWS_SESSION_TOKEN with explicit per-check keys.
		sessionToken, stFromEnv = envFallbackWithSource("", "AWS_SESSION_TOKEN")
	}
	if accessKey == "" || secretKey == "" {
		return 3, "UNKNOWN - check_aws requires AWS credentials (--access-key/--secret-key or AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY)"
	}
	if guardErr := checkCustomEndpointCredGuard("check_aws", akFromEnv || skFromEnv || stFromEnv, strings.TrimSpace(*endpoint) != "", "--endpoint"); guardErr != nil {
		return probeResultf(3, "", "UNKNOWN - %v", guardErr)
	}

	m := strings.ToLower(strings.TrimSpace(*mode))
	aws := awsQueryClient{
		env:          env,
		api:          cloudAPI{env: env, label: "AWS", insecure: *insecure, identity: m == "sts"},
		region:       region,
		endpoint:     *endpoint,
		accessKey:    accessKey,
		secretKey:    secretKey,
		sessionToken: sessionToken,
		insecure:     *insecure,
		now:          env.clockOrReal().Now().UTC(),
	}

	switch m {
	case "sts":
		return checkAWSSTS(ctx, aws)
	case "ec2":
		return checkAWSEC2(ctx, aws, *instanceID)
	case "rds":
		return checkAWSRDS(ctx, aws, *dbInstance)
	case "cloudwatch":
		return checkAWSCloudWatch(ctx, aws, *namespace, *metric, *stat, dims, *period, *window, *warnRaw, *critRaw)
	case "s3":
		return checkAWSS3(ctx, aws, *bucket, *key)
	default:
		return probeResultf(3, "", "UNKNOWN - check_aws unsupported mode %q (sts|ec2|rds|cloudwatch|s3)", *mode)
	}
}
