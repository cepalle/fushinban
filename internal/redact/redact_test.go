// SPDX-License-Identifier: AGPL-3.0-or-later

package redact

import (
	"strings"
	"testing"
)

func TestIsSecretKey(t *testing.T) {
	positives := []string{
		"password", "PASSWORD", "db_passwd", "pwd", "client_secret", "api_key",
		"apikey", "access_key", "private_key", "token", "webhook_url", "community",
		"passphrase", "credential", "authorization", "dbPass", "auth_header", "x_pass",
		"secret_key", "secretkey", "consumer_key", "consumerkey",
		"session_token", "sessiontoken", "app_secret", "appsecret",
	}
	for _, k := range positives {
		if !IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = false, want true", k)
		}
	}
	negatives := []string{
		"", "   ", "hostname", "author", "authority", "bypass", "compass", "latency_ms",
	}
	for _, k := range negatives {
		if IsSecretKey(k) {
			t.Errorf("IsSecretKey(%q) = true, want false", k)
		}
	}
}

func TestSecretOutputString(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		forbid []string
		keep   []string
	}{
		{
			name:   "JSON and Python dict kv",
			in:     `{"password":"my\"escaped\"pw","api_key": "sk-123456"} {'token': 'py-tok-999'}`,
			forbid: []string{`my\"escaped\"pw`, "sk-123456", "py-tok-999"},
			keep:   []string{"password", "api_key", "token", "[REDACTED]"},
		},
		{
			name:   "attached CLI and SNMP short flags",
			in:     `check_mysql -pMySqlPass -u monitor; check_snmp -Cpublic -Aauthpw -Xprivpw host`,
			forbid: []string{"MySqlPass", "public", "authpw", "privpw"},
			keep:   []string{"-p[REDACTED]", "-C[REDACTED]", "-A[REDACTED]", "-X[REDACTED]"},
		},
		{
			name:   "spaced flags and escaped double quotes",
			in:     `--password "a\"b\"c" --token 'tok123' -A authval`,
			forbid: []string{`a\"b\"c`, "tok123", "authval"},
			keep:   []string{"[REDACTED]"},
		},
		{
			name:   "URL creds empty user and at-sign in password",
			in:     `redis://:emptypw@10.0.0.1:6379 postgres://u:p@ss@word@db.local:5432/app`,
			forbid: []string{"emptypw", "p@ss@word"},
			keep:   []string{"redis://:[REDACTED]@10.0.0.1:6379", "postgres://u:[REDACTED]@db.local:5432/app"},
		},
		{
			name:   "webhook URL",
			in:     `https://hooks.slack.com/services/T00/B00/XXXX`,
			forbid: []string{"T00/B00/XXXX"},
			keep:   []string{"https://hooks.slack.com/[REDACTED]"},
		},
		{
			name:   "bearer and basic auth",
			in:     `Authorization: Bearer abcdef123456; Basic dXNlcjpwYXNz`,
			forbid: []string{"abcdef123456", "dXNlcjpwYXNz"},
			keep:   []string{"Bearer [REDACTED]", "Basic [REDACTED]"},
		},
		{
			name:   "JWT AWS GitHub GitLab",
			in:     `jwt=eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.sigpart12345678 aws=AKIAIOSFODNN7EXAMPLE gh=ghp_1234567890abcdefghijklmnopqrstuvwx gl=glpat-1234567890abcdefghij`,
			forbid: []string{"eyJhbGciOiJSUzI1NiJ9", "AKIAIOSFODNN7EXAMPLE", "ghp_1234567890abcdefghijklmnopqrstuvwx", "glpat-1234567890abcdefghij"},
			keep:   []string{"[REDACTED]"},
		},
		{
			name:   "complete and truncated PEM private key",
			in:     "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIsecretkeymaterial\n-----END EC PRIVATE KEY-----\n-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAtruncated",
			forbid: []string{"MHcCAQEEIsecretkeymaterial", "MIIEowIBAAKCAQEAtruncated"},
			keep:   []string{"[REDACTED]"},
		},
		{
			name:   "cloud probe credential flags and KV",
			in:     `check_aws --secret-key=awsSec123 --session-token sessTok456; check_ovh --app-secret ovhApp789 --consumer-key ovhCons012; check_cloudflare --api-token cfTok345 --bearer-token brTok678 --credentials-file /etc/gcp/sa.json; {"secret_key":"kvSec1","consumer_key":"kvCons2"}`,
			forbid: []string{"awsSec123", "sessTok456", "ovhApp789", "ovhCons012", "cfTok345", "brTok678", "/etc/gcp/sa.json", "kvSec1", "kvCons2"},
			keep:   []string{"[REDACTED]"},
		},
		{
			name:   "single-dash long flags across all built-in plugins",
			in:     `check_redis -password redisPw123; check_postgres -password=pgPw456 -U postgres; check_aws -access-key myAK111 -secret-key awsSec222 -session-token awsSess333 -period 300; check_ovh -app-secret ovhApp444 -consumer-key ovhCons555 -bearer-token ovhBr666 -page public-cloud; check_azure -client-secret azSec777 -access-token azTok888; check_gcp -credentials-file /etc/gcp/sa.json -access-token gcpTok999 -project prod-1; check_scaleway -secret-key scwSec111; check_cloudflare -api-token cfTok222 -pool-id pool-9; check_json -bearer jsonBr333 -path components.db; check_snmp -community snmpComm -authpassword snmpAuth -privpassword snmpPriv -c 90; notify_smtp -P smtpPw -u smtpUsr`,
			forbid: []string{"redisPw123", "pgPw456", "myAK111", "awsSec222", "awsSess333", "ovhApp444", "ovhCons555", "ovhBr666", "azSec777", "azTok888", "/etc/gcp/sa.json", "gcpTok999", "scwSec111", "cfTok222", "jsonBr333", "snmpComm", "snmpAuth", "snmpPriv", "smtpPw", "smtpUsr"},
			keep:   []string{"-password [REDACTED]", "-password=[REDACTED]", "-U postgres", "-period 300", "-page public-cloud", "-project prod-1", "-pool-id pool-9", "-path components.db", "-c 90", "-privpassword [REDACTED]"},
		},
		{
			name:   "single-dash -password never mangled into -p[REDACTED] leaking value",
			in:     `check_redis -H 10.0.0.1 -password SuperSecretValue`,
			forbid: []string{"SuperSecretValue", "-p[REDACTED]"},
			keep:   []string{"-password [REDACTED]"},
		},
		{
			name:   "attached short flag with base64 equals",
			in:     `check_mysql -pMyBase64== -H db.local`,
			forbid: []string{"MyBase64", "=="},
			keep:   []string{"-p[REDACTED]", "-H db.local"},
		},
		{
			name: "preserves bang outputs without rewriting",
			in:   "WARNING!DiskFull",
			keep: []string{"WARNING!DiskFull"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SecretOutputString(tc.in)
			for _, f := range tc.forbid {
				if strings.Contains(got, f) {
					t.Errorf("SecretOutputString leaked %q in %q", f, got)
				}
			}
			for _, k := range tc.keep {
				if !strings.Contains(got, k) {
					t.Errorf("SecretOutputString lost %q in %q", k, got)
				}
			}
			// Redaction must be idempotent.
			if again := SecretOutputString(got); again != got {
				t.Errorf("SecretOutputString not idempotent:\nfirst:  %q\nsecond: %q", got, again)
			}
		})
	}
}

func TestIsSecretFlagArg(t *testing.T) {
	positives := []string{
		"-p", "-P", "-u", "-a", "-A", "-X", "-C",
		"--password", "-password", "--PASSWORD", "-Password",
		"--passwd", "-passwd", "--pass", "-pass", "--passphrase", "-passphrase",
		"--token", "-token", "--secret", "-secret",
		"--secret-key", "-secret-key", "--app-secret", "-app-secret",
		"--consumer-key", "-consumer-key", "--session-token", "-session-token",
		"--api-token", "-api-token", "--bearer-token", "-bearer-token",
		"--bearer", "-bearer", "--access-token", "-access-token",
		"--access-key", "-access-key", "--client-secret", "-client-secret",
		"--credentials-file", "-credentials-file", "--private-key", "-private-key",
		"--api-key", "-api-key", "--apikey", "-apikey",
		"--auth", "-auth", "--auth-token", "-auth-token",
		"--auth-pass", "-auth-pass", "--authpasswd", "-authpasswd", "--authpassword", "-authpassword",
		"--priv-pass", "-priv-pass", "--privpasswd", "-privpasswd", "--privpassword", "-privpassword",
		"--community", "-community",
	}
	for _, f := range positives {
		if !IsSecretFlagArg(f) {
			t.Errorf("IsSecretFlagArg(%q) = false, want true", f)
		}
	}
	negatives := []string{
		"", " ", "password", "-", "--", "---password",
		"-c", "-x", "-H", "-w", "-U", "-o", "-s", "-k", "-S", "-n",
		"--mode", "-mode", "--endpoint", "-endpoint", "--port", "-port", "-path", "-period",
		"--password=inline", "-password=inline", "-pAttached", "-Cpublic",
	}
	for _, f := range negatives {
		if IsSecretFlagArg(f) {
			t.Errorf("IsSecretFlagArg(%q) = true, want false", f)
		}
	}
}

func TestSecretString_NagiosBangArgs(t *testing.T) {
	got := SecretString("check_http!arg1!arg2\nline2")
	if got != "check_http![REDACTED]![REDACTED]" {
		t.Fatalf("SecretString multiline bang args = %q, want check_http![REDACTED]![REDACTED]", got)
	}
	if SecretString("") != "" {
		t.Fatal("expected empty string unchanged")
	}
}

func TestCustomVars(t *testing.T) {
	if CustomVars(nil) != nil {
		t.Fatal("expected nil map preserved")
	}
	in := map[string]string{
		"_TEAM":       "platform",
		"_API_KEY":    "secret123",
		"$USER1$":     "/usr/lib/nagios/plugins",
		"NOTE":        `{"password":"hidden"}`,
		"DESCRIPTION": "plain text",
	}
	got := CustomVars(in)
	if got["_API_KEY"] != "[REDACTED]" || got["$USER1$"] != "[REDACTED]" {
		t.Fatalf("expected secret keys redacted, got %+v", got)
	}
	if strings.Contains(got["NOTE"], "hidden") {
		t.Fatalf("expected value secret redacted, got %q", got["NOTE"])
	}
	if got["_TEAM"] != "platform" || got["DESCRIPTION"] != "plain text" {
		t.Fatalf("unexpected mutation of benign values: %+v", got)
	}
}

func FuzzRedact(f *testing.F) {
	f.Add("")
	f.Add(`{"password":"secret"}`)
	f.Add("check_http!a!b\nc")
	f.Add("postgres://u:p@ss@host:5432/db")
	f.Add("-----BEGIN RSA PRIVATE KEY-----\nabc")
	f.Fuzz(func(t *testing.T, s string) {
		_ = SecretString(s)
		_ = SecretOutputString(s)
	})
}

func BenchmarkSecretOutputString_Clean(b *testing.B) {
	s := "HTTP OK - 200 OK - 14.2ms response time on /healthz | rta=14.2ms;100;500;0"
	b.ReportAllocs()
	for b.Loop() {
		_ = SecretOutputString(s)
	}
}

func BenchmarkSecretOutputString_WithSecrets(b *testing.B) {
	s := `ERROR auth failed: Authorization: Bearer abcdef123456 {"password":"secret","api_key":"tok-123"} redis://:pw@10.0.0.1:6379`
	b.ReportAllocs()
	for b.Loop() {
		_ = SecretOutputString(s)
	}
}

func TestSecretKVStemCoverageAndFlagDashBoundary(t *testing.T) {
	// Every keyword branch in secretKVRe must trigger hasSecretKVStem and redact cleanly.
	kvKeywords := []string{
		"password", "PASSWD", "Pwd", "secret", "secret_key", "secret-key",
		"app_secret", "consumer_key", "session_token", "token", "api_token",
		"bearer_token", "api_key", "access_key", "access_token", "private_key",
		"client_secret", "auth_token", "auth_pass", "auth_passwd", "auth_password",
		"priv_pass", "priv_passwd", "priv_password", "passphrase", "community",
		"webhook", "webhook_url", "X-API-Key", "X-Auth-Token",
	}
	for _, kw := range kvKeywords {
		in := kw + "=SuperSecretVal123"
		if !hasSecretKVStem(in) {
			t.Errorf("hasSecretKVStem(%q) = false, want true", in)
		}
		got := SecretOutputString(in)
		if strings.Contains(got, "SuperSecretVal123") {
			t.Errorf("SecretOutputString(%q) leaked value: %q", in, got)
		}
	}

	// Hyphenated words (no whitespace before '-') should not trigger hasFlagDash,
	// while start-of-string and whitespace-prefixed flags MUST trigger and redact.
	if hasFlagDash("web-prod-01 check-http rta=12ms") {
		t.Fatal("expected hyphenated host/check names not to trigger hasFlagDash")
	}
	for _, flagged := range []string{
		"-pMySecret",
		"cmd -p MySecret",
		"cmd\t-pMySecret",
		"line1\n--password=MySecret",
		"line1\r-CMySecret",
	} {
		if !hasFlagDash(flagged) {
			t.Errorf("hasFlagDash(%q) = false, want true", flagged)
		}
		if got := SecretOutputString(flagged); strings.Contains(got, "MySecret") {
			t.Errorf("SecretOutputString(%q) leaked secret: %q", flagged, got)
		}
	}
}
