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
		})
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
