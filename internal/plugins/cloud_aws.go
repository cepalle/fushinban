// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

func checkAWS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_aws", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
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
		return 3, fmt.Sprintf("UNKNOWN - check_aws args: %v", err)
	}

	region := envFallback(*regionFlag, "AWS_REGION", "AWS_DEFAULT_REGION")
	if region == "" {
		region = "us-east-1"
	}
	accessKey := envFallback(*accessKeyFlag, "AWS_ACCESS_KEY_ID")
	secretKey := envFallback(*secretKeyFlag, "AWS_SECRET_ACCESS_KEY")
	sessionToken := envFallback(*sessionTokFlag, "AWS_SESSION_TOKEN")
	if accessKey == "" || secretKey == "" {
		return 3, "UNKNOWN - check_aws requires AWS credentials (--access-key/--secret-key or AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY)"
	}

	now := env.clockOrReal().Now().UTC()
	m := strings.ToLower(strings.TrimSpace(*mode))

	callQuery := func(service, defaultHost string, q url.Values) (int, []byte, float64, error) {
		base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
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
		hdrs := signAWSv4(http.MethodGet, u, service, region, accessKey, secretKey, sessionToken, nil, now)
		code, _, body, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodGet, u.String(), hdrs, nil)
		return code, body, elapsedMs, err
	}

	switch m {
	case "sts":
		q := url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}}
		code, body, elapsedMs, err := callQuery("sts", fmt.Sprintf("sts.%s.amazonaws.com", region), q)
		if err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - STS %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AWS CRITICAL - STS HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Account string `xml:"GetCallerIdentityResult>Account"`
			Arn     string `xml:"GetCallerIdentityResult>Arn"`
		}
		if err := xml.Unmarshal(body, &out); err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - STS parse error: %v | time=%.2fms", err, elapsedMs)
		}
		return 0, fmt.Sprintf("AWS OK - STS account=%s arn=%s (%.1fms) | time=%.2fms", out.Account, out.Arn, elapsedMs, elapsedMs)

	case "ec2":
		if strings.TrimSpace(*instanceID) == "" {
			return 3, "UNKNOWN - check_aws --mode ec2 requires --instance-id"
		}
		q := url.Values{
			"Action":              {"DescribeInstanceStatus"},
			"Version":             {"2016-11-15"},
			"IncludeAllInstances": {"true"},
			"InstanceId.1":        {strings.TrimSpace(*instanceID)},
		}
		code, body, elapsedMs, err := callQuery("ec2", fmt.Sprintf("ec2.%s.amazonaws.com", region), q)
		if err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - EC2 %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AWS CRITICAL - EC2 HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
		}
		var out struct {
			Items []struct {
				InstanceID     string `xml:"instanceId"`
				StateName      string `xml:"instanceState>name"`
				SystemStatus   string `xml:"systemStatus>status"`
				InstanceStatus string `xml:"instanceStatus>status"`
				Events         []struct {
					Code string `xml:"code"`
				} `xml:"eventsSet>item"`
			} `xml:"instanceStatusSet>item"`
		}
		if err := xml.Unmarshal(body, &out); err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_aws EC2 invalid XML: %v", err)
		}
		if len(out.Items) == 0 {
			return 2, fmt.Sprintf("AWS CRITICAL - EC2 instance %s not found | time=%.2fms", *instanceID, elapsedMs)
		}
		it := out.Items[0]
		perf := fmt.Sprintf("time=%.2fms events=%d", elapsedMs, len(it.Events))
		if !strings.EqualFold(it.StateName, "running") {
			return 2, fmt.Sprintf("AWS CRITICAL - EC2 %s state=%s | %s", it.InstanceID, it.StateName, perf)
		}
		if strings.EqualFold(it.SystemStatus, "impaired") || strings.EqualFold(it.InstanceStatus, "impaired") {
			return 2, fmt.Sprintf("AWS CRITICAL - EC2 %s system=%s instance=%s | %s", it.InstanceID, it.SystemStatus, it.InstanceStatus, perf)
		}
		if !strings.EqualFold(it.SystemStatus, "ok") || !strings.EqualFold(it.InstanceStatus, "ok") || len(it.Events) > 0 {
			return 1, fmt.Sprintf("AWS WARNING - EC2 %s state=%s system=%s instance=%s events=%d | %s", it.InstanceID, it.StateName, it.SystemStatus, it.InstanceStatus, len(it.Events), perf)
		}
		return 0, fmt.Sprintf("AWS OK - EC2 %s running (system=ok, instance=ok, %.1fms) | %s", it.InstanceID, elapsedMs, perf)

	case "rds":
		if strings.TrimSpace(*dbInstance) == "" {
			return 3, "UNKNOWN - check_aws --mode rds requires --db-instance"
		}
		q := url.Values{
			"Action":               {"DescribeDBInstances"},
			"Version":              {"2014-10-31"},
			"DBInstanceIdentifier": {strings.TrimSpace(*dbInstance)},
		}
		code, body, elapsedMs, err := callQuery("rds", fmt.Sprintf("rds.%s.amazonaws.com", region), q)
		if err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - RDS %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AWS CRITICAL - RDS HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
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
			return 3, fmt.Sprintf("UNKNOWN - check_aws RDS invalid XML: %v", err)
		}
		if len(out.Items) == 0 {
			return 2, fmt.Sprintf("AWS CRITICAL - RDS %s not found | time=%.2fms", *dbInstance, elapsedMs)
		}
		db := out.Items[0]
		perf := fmt.Sprintf("allocated_gb=%dGB time=%.2fms", db.AllocatedStorage, elapsedMs)
		switch strings.ToLower(db.Status) {
		case "available":
			return 0, fmt.Sprintf("AWS OK - RDS %s available (multi_az=%t, %dGB) | %s", db.ID, db.MultiAZ, db.AllocatedStorage, perf)
		case "backing-up", "maintenance", "modifying", "upgrading", "starting", "rebooting", "storage-optimization":
			return 1, fmt.Sprintf("AWS WARNING - RDS %s status=%s | %s", db.ID, db.Status, perf)
		default:
			return 2, fmt.Sprintf("AWS CRITICAL - RDS %s status=%s | %s", db.ID, db.Status, perf)
		}

	case "cloudwatch":
		if strings.TrimSpace(*metric) == "" {
			return 3, "UNKNOWN - check_aws --mode cloudwatch requires --metric"
		}
		if *period <= 0 || *window <= 0 {
			return 3, "UNKNOWN - check_aws --period and --window must be positive"
		}
		q := url.Values{
			"Action":       {"GetMetricStatistics"},
			"Version":      {"2010-08-01"},
			"Namespace":    {strings.TrimSpace(*namespace)},
			"MetricName":   {strings.TrimSpace(*metric)},
			"StartTime":    {now.Add(-time.Duration(*window) * time.Second).Format(time.RFC3339)},
			"EndTime":      {now.Format(time.RFC3339)},
			"Period":       {strconv.Itoa(*period)},
			"Statistics.1": {strings.TrimSpace(*stat)},
		}
		for i, d := range dims {
			dn, dv, ok := strings.Cut(d, "=")
			if !ok || strings.TrimSpace(dn) == "" {
				return 3, "UNKNOWN - check_aws invalid --dimension (expected Name=Value)"
			}
			q.Set(fmt.Sprintf("Dimensions.member.%d.Name", i+1), strings.TrimSpace(dn))
			q.Set(fmt.Sprintf("Dimensions.member.%d.Value", i+1), strings.TrimSpace(dv))
		}
		code, body, elapsedMs, err := callQuery("monitoring", fmt.Sprintf("monitoring.%s.amazonaws.com", region), q)
		if err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - CloudWatch %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AWS CRITICAL - CloudWatch HTTP %d: %s | time=%.2fms", code, shortHTTPBodyMsg(body), elapsedMs)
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
			return 3, fmt.Sprintf("UNKNOWN - check_aws CloudWatch invalid XML: %v", err)
		}
		if len(out.Points) == 0 {
			return 3, fmt.Sprintf("UNKNOWN - AWS CloudWatch %s/%s returned no datapoints | time=%.2fms", *namespace, *metric, elapsedMs)
		}
		latest := out.Points[0]
		latestTime, _ := time.Parse(time.RFC3339, latest.Timestamp)
		for _, p := range out.Points[1:] {
			if pt, err := time.Parse(time.RFC3339, p.Timestamp); err == nil && pt.After(latestTime) {
				latest = p
				latestTime = pt
			}
		}
		var val float64
		switch strings.ToLower(strings.TrimSpace(*stat)) {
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
		rc, wp, cp, wl, cl, rErr := evalNumericRanges(val, *warnRaw, *critRaw)
		if rErr != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_aws %v", rErr)
		}
		ml := sanitizeMetricLabel(*metric)
		perf := fmt.Sprintf("%s=%.2f;%s;%s time=%.2fms", ml, val, wp, cp, elapsedMs)
		if rc == 2 {
			return 2, fmt.Sprintf("AWS CRITICAL - %s/%s %s=%.2f (threshold %s) | %s", *namespace, *metric, *stat, val, cl, perf)
		}
		if rc == 1 {
			return 1, fmt.Sprintf("AWS WARNING - %s/%s %s=%.2f (threshold %s) | %s", *namespace, *metric, *stat, val, wl, perf)
		}
		return 0, fmt.Sprintf("AWS OK - %s/%s %s=%.2f %s | %s", *namespace, *metric, *stat, val, latest.Unit, perf)

	case "s3":
		bName := strings.TrimSpace(*bucket)
		if bName == "" {
			return 3, "UNKNOWN - check_aws --mode s3 requires --bucket"
		}
		base := strings.TrimRight(strings.TrimSpace(*endpoint), "/")
		var target string
		if base != "" {
			target = base + "/" + awsURIEncode(bName, true)
		} else {
			target = fmt.Sprintf("https://%s.s3.%s.amazonaws.com/", bName, region)
		}
		objKey := strings.TrimPrefix(strings.TrimSpace(*key), "/")
		if objKey != "" {
			target = strings.TrimRight(target, "/") + "/" + awsURIEncode(objKey, false)
		}
		u, err := url.Parse(target)
		if err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_aws invalid S3 URL: %v", err)
		}
		hdrs := signAWSv4(http.MethodHead, u, "s3", region, accessKey, secretKey, sessionToken, nil, now)
		code, _, _, elapsedMs, err := doCloudRequest(ctx, env, *insecure, http.MethodHead, u.String(), hdrs, nil)
		if err != nil {
			return 2, fmt.Sprintf("AWS CRITICAL - S3 %v", err)
		}
		if code != http.StatusOK {
			return 2, fmt.Sprintf("AWS CRITICAL - S3 %s HTTP %d (%.1fms) | time=%.2fms", bName, code, elapsedMs, elapsedMs)
		}
		return 0, fmt.Sprintf("AWS OK - S3 %s reachable (HTTP %d, %.1fms) | time=%.2fms", bName, code, elapsedMs, elapsedMs)

	default:
		return 3, fmt.Sprintf("UNKNOWN - check_aws unsupported mode %q (sts|ec2|rds|cloudwatch|s3)", *mode)
	}
}
