// SPDX-License-Identifier: AGPL-3.0-or-later

package redact

import (
	"regexp"
	"strings"
)

var (
	// Matches long/short secret CLI flags with whitespace, '=', or attached short-flag values (-pSecret).
	secretFlagRe     = regexp.MustCompile(`(?i)(\s|^)(--(?:password|passwd|pass|token|secret|secret-key|app-secret|consumer-key|session-token|api-token|bearer-token|credentials-file|api-key|apikey|auth-token|auth-pass|authpasswd|authpassword|priv-pass|privpasswd|privpassword|client-secret|access-token|auth|bearer|community)|-[PuAa])(\s+|=)("(?:\\.|[^"\\])*"|'[^']*'|[^\s'"]+)`)
	secretAttachedRe = regexp.MustCompile(`(\s|^)(-p|-C|-A|-X)([^\s='"]+)`)
	snmpSecretFlagRe = regexp.MustCompile(`(\s|^)(-[CAX])(\s+|=)("(?:\\.|[^"\\])*"|'[^']*'|[^\s'"]+)`)
	// Matches plain key=val, key: val, JSON {"password":"..."}, and Python dicts {'token': '...'}.
	secretKVRe = regexp.MustCompile(`(?i)(["']?)\b(password|passwd|pwd|secret|secret[_-]?key|app[_-]?secret|consumer[_-]?key|session[_-]?token|token|api[_-]?token|bearer[_-]?token|api[_-]?key|access[_-]?key|access[_-]?token|private[_-]?key|client[_-]?secret|auth[_-]?token|auth[_-]?pass(?:wd|word)?|priv[_-]?pass(?:wd|word)?|passphrase|community|webhook(?:[_-]?url)?|x-api-key|x-auth-token)\b(["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'[^']*'|[^\s,'";}\]]+)`)
	// Supports optional empty user (://:pass@host) and greedy password containing '@' up to the final '@' before host.
	secretURLCreds   = regexp.MustCompile(`(://[^/\s:@]*:)([^\s/]+)(@)`)
	webhookURLRe     = regexp.MustCompile(`(?i)(https?://)(hooks\.slack\.com|(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/webhooks|[a-z0-9.-]*(?:webhook\.office\.com|logic\.azure\.com)|events\.pagerduty\.com|(?:hooks|webhooks?)\.[a-z0-9.-]+|[^/\s'"<>?#]+/webhooks?)([/?#][^\s'"<>]*)`)
	bearerTokenRe    = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=-]{6,})`)
	basicAuthRe      = regexp.MustCompile(`(?i)(basic\s+)([A-Za-z0-9+/=]{4,})`)
	nagiosBangArgsRe = regexp.MustCompile(`(?s)^([A-Za-z0-9_.:/-]+)(!.+)$`)
	secretPassKeyRe  = regexp.MustCompile(`(?:(?i)(?:^|[^a-z])pass(?:[^a-z]|$)|pass(?:wd|word|phrase))|[a-z0-9]Pass(?:$|[A-Z_])`)
	secretAuthKeyRe  = regexp.MustCompile(`(?i)auth`)

	// Additional patterns for check outputs persisted in shared dictionaries.
	// Also matches truncated PEM blocks missing the trailing END marker.
	pemPrivateKeyRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|[\s\S]*)`)
	jwtTokenRe      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	awsAccessKeyRe  = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	gitTokenRe      = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{20,})\b`)
)

// IsSecretKey reports whether a custom variable or metadata key likely holds a secret.
func IsSecretKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	if lk == "" {
		return false
	}
	for _, marker := range []string{
		"community", "password", "passwd", "pwd", "secret", "token",
		"webhook", "access_key", "accesskey", "private_key", "privatekey",
		"secret_key", "secretkey", "consumer_key", "consumerkey",
		"session_token", "sessiontoken", "app_secret", "appsecret",
		"api_key", "apikey", "passphrase", "credential", "authorization",
	} {
		if strings.Contains(lk, marker) {
			return true
		}
	}
	if secretPassKeyRe.MatchString(strings.TrimSpace(k)) {
		return true
	}
	if secretAuthKeyRe.MatchString(lk) && lk != "author" && lk != "authority" {
		return true
	}
	return false
}

// SecretString masks secrets in command lines (including Nagios !arg1!arg2 syntax) and text.
func SecretString(s string) string {
	if s == "" {
		return s
	}
	if m := nagiosBangArgsRe.FindStringSubmatch(s); len(m) == 3 {
		parts := strings.Split(m[2], "!")
		var b strings.Builder
		b.WriteString(m[1])
		for _, part := range parts[1:] {
			b.WriteByte('!')
			if part != "" {
				b.WriteString("[REDACTED]")
			}
		}
		return b.String()
	}
	return SecretOutputString(s)
}

// SecretOutputString masks secrets in check outputs without rewriting Nagios !arg1!arg2 syntax.
func SecretOutputString(s string) string {
	if s == "" {
		return s
	}
	out := s
	if strings.Contains(out, "-----BEGIN ") {
		out = pemPrivateKeyRe.ReplaceAllString(out, "[REDACTED]")
	}
	if strings.Contains(out, "eyJ") {
		out = jwtTokenRe.ReplaceAllString(out, "[REDACTED]")
	}
	if strings.Contains(out, "AKIA") || strings.Contains(out, "ASIA") {
		out = awsAccessKeyRe.ReplaceAllString(out, "[REDACTED]")
	}
	if strings.Contains(out, "gh") || strings.Contains(out, "glpat-") {
		out = gitTokenRe.ReplaceAllString(out, "[REDACTED]")
	}
	if hasScheme := strings.Contains(out, "://"); hasScheme {
		if strings.IndexByte(out, '@') >= 0 {
			out = secretURLCreds.ReplaceAllString(out, "${1}[REDACTED]${3}")
		}
		out = webhookURLRe.ReplaceAllString(out, "${1}${2}/[REDACTED]")
	}
	if hasFlagDash(out) {
		out = snmpSecretFlagRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
		out = secretFlagRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
		out = secretAttachedRe.ReplaceAllString(out, "${1}${2}[REDACTED]")
	}
	if strings.IndexByte(out, ':') >= 0 || strings.IndexByte(out, '=') >= 0 {
		out = secretKVRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
	}
	if containsFoldASCII(out, "bearer") {
		out = bearerTokenRe.ReplaceAllString(out, "${1}[REDACTED]")
	}
	if containsFoldASCII(out, "basic") {
		out = basicAuthRe.ReplaceAllString(out, "${1}[REDACTED]")
	}
	return out
}

func hasFlagDash(s string) bool {
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '-' {
			n := s[i+1]
			if n == '-' || (n >= 'a' && n <= 'z') || (n >= 'A' && n <= 'Z') {
				return true
			}
		}
	}
	return false
}

// containsFoldASCII reports whether s contains lowercase ASCII needle case-insensitively.
func containsFoldASCII(s, needle string) bool {
	nl := len(needle)
	if nl == 0 {
		return true
	}
	if len(s) < nl {
		return false
	}
	first := needle[0]
	limit := len(s) - nl
	for i := 0; i <= limit; i++ {
		if (s[i] | 0x20) != first {
			continue
		}
		matched := true
		for j := 1; j < nl; j++ {
			if (s[i+j] | 0x20) != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// CustomVars returns a redacted copy of custom variable maps.
func CustomVars(vars map[string]string) map[string]string {
	if len(vars) == 0 {
		return vars
	}
	cp := make(map[string]string, len(vars))
	for k, v := range vars {
		if IsSecretKey(k) || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(k)), "$USER") {
			cp[k] = "[REDACTED]"
		} else {
			cp[k] = SecretString(v)
		}
	}
	return cp
}
