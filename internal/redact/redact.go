// SPDX-License-Identifier: AGPL-3.0-or-later

package redact

import (
	"regexp"
	"strings"
)

var (
	// secretLongFlagNames is the single canonical list of long CLI secret flags
	// shared by IsSecretFlagArg and secretFlagRe (matching both --flag and -flag).
	// Longer prefixes are listed first so alternation always prefers the full name.
	secretLongFlagNames = []string{
		"authpassword", "authpasswd", "auth-pass", "auth-token",
		"privpassword", "privpasswd", "priv-pass",
		"password", "passphrase", "passwd", "pass",
		"secret-key", "app-secret", "consumer-key", "session-token",
		"api-token", "bearer-token", "access-token", "access-key",
		"client-secret", "credentials-file", "private-key",
		"api-key", "apikey",
		"token", "secret", "auth", "bearer", "community",
	}

	secretLongFlagSet = func() map[string]struct{} {
		m := make(map[string]struct{}, len(secretLongFlagNames))
		for _, name := range secretLongFlagNames {
			m[name] = struct{}{}
		}
		return m
	}()

	// Matches long secret CLI flags (both --flag and -flag, case-insensitively) and
	// case-sensitive short secret flags (-p, -P, -u, -a, -A, -X, -C) with whitespace or '='.
	secretFlagRe = regexp.MustCompile(`(\s|^)(--?(?i:` + strings.Join(secretLongFlagNames, "|") + `)|-[PpuaAXC])(\s+|=)("(?:\\.|[^"\\])*"|'[^']*'|[^\s'"]+)`)
	// Matches attached short-flag values (-pSecret, -Cpublic, -Aauthpw, -Xprivpw);
	// runs AFTER secretFlagRe and skips multi-character flag names via ReplaceAllStringFunc.
	secretAttachedRe = regexp.MustCompile(`(\s|^)(-[pCAX])([^\s'"]+)`)
	// Matches plain key=val, key: val, JSON {"password":"..."}, and Python dicts {'token': '...'}.
	// Matches [REDACTED] as a complete token so redacting already-redacted flag values stays idempotent.
	secretKVRe = regexp.MustCompile(`(?i)(["']?)\b(password|passwd|pwd|secret|secret[_-]?key|app[_-]?secret|consumer[_-]?key|session[_-]?token|token|api[_-]?token|bearer[_-]?token|api[_-]?key|access[_-]?key|access[_-]?token|private[_-]?key|client[_-]?secret|auth[_-]?token|auth[_-]?pass(?:wd|word)?|priv[_-]?pass(?:wd|word)?|passphrase|community|webhook(?:[_-]?url)?|x-api-key|x-auth-token)\b(["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'[^']*'|\[REDACTED\]|[^\s,'";}\]]+)`)
	// Supports optional empty user (://:pass@host) and greedy password containing '@' up to the final '@' before host.
	secretURLCreds   = regexp.MustCompile(`(://[^/\s:@]*:)([^\s/]+)(@)`)
	webhookURLRe     = regexp.MustCompile(`(?i)(https?://)(hooks\.slack\.com|(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/webhooks|[a-z0-9.-]*(?:webhook\.office\.com|logic\.azure\.com)|events\.pagerduty\.com|(?:hooks|webhooks?)\.[a-z0-9.-]+|[^/\s'"<>?#]+/webhooks?)([/?#][^\s'"<>]*)`)
	bearerTokenRe    = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=-]{6,})`)
	basicAuthRe      = regexp.MustCompile(`(?i)(basic\s+)([A-Za-z0-9+/=]{4,})`)
	nagiosBangArgsRe = regexp.MustCompile(`(?s)^([A-Za-z0-9_.:/-]+)(!.+)$`)
	secretPassKeyRe  = regexp.MustCompile(`(?:(?i)(?:^|[^a-z])pass(?:[^a-z]|$)|pass(?:wd|word|phrase))|[a-z0-9]Pass(?:$|[A-Z_])`)

	secretKeyMarkers = []string{
		"community", "password", "passwd", "pwd", "secret", "token",
		"webhook", "access_key", "accesskey", "private_key", "privatekey",
		"secret_key", "secretkey", "consumer_key", "consumerkey",
		"session_token", "sessiontoken", "app_secret", "appsecret",
		"api_key", "apikey", "passphrase", "credential", "authorization",
	}

	// Additional patterns for check outputs persisted in shared dictionaries.
	// Also matches truncated PEM blocks missing the trailing END marker.
	pemPrivateKeyRe = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----|[\s\S]*)`)
	jwtTokenRe      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	awsAccessKeyRe  = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	gitTokenRe      = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|glpat-[A-Za-z0-9_-]{20,})\b`)
)

// IsSecretFlagArg reports whether a standalone CLI argv flag token (with either
// "--" or "-" prefix, without an inline "=value") expects a secret as the next argument.
func IsSecretFlagArg(flag string) bool {
	s := strings.TrimSpace(flag)
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	if strings.ContainsRune(s, '=') {
		return false
	}
	if len(s) == 2 {
		switch s {
		case "-p", "-P", "-u", "-a", "-A", "-X", "-C":
			return true
		default:
			return false
		}
	}
	name := strings.TrimPrefix(s, "--")
	if name == s {
		name = strings.TrimPrefix(s, "-")
	}
	if strings.HasPrefix(name, "-") {
		return false
	}
	_, ok := secretLongFlagSet[strings.ToLower(name)]
	return ok
}

func isKnownMultiCharFlag(flag string) bool {
	if IsSecretFlagArg(flag) {
		return true
	}
	switch strings.ToLower(flag) {
	case "-path", "-port", "-period", "-project", "-page", "-pool-id",
		"-product", "-phase", "-proxy", "-prefix", "-profile", "-proto",
		"-protocol", "-pid", "-plugin", "-poll", "-persist", "-persistent":
		return true
	}
	return false
}

// IsSecretKey reports whether a custom variable or metadata key likely holds a secret.
func IsSecretKey(k string) bool {
	trimmed := strings.TrimSpace(k)
	if trimmed == "" {
		return false
	}
	lk := strings.ToLower(trimmed)
	for _, marker := range secretKeyMarkers {
		if strings.Contains(lk, marker) {
			return true
		}
	}
	if strings.Contains(lk, "pass") && secretPassKeyRe.MatchString(trimmed) {
		return true
	}
	if strings.Contains(lk, "auth") && lk != "author" && lk != "authority" {
		return true
	}
	return false
}

// SecretString masks secrets in command lines (including Nagios !arg1!arg2 syntax) and text.
func SecretString(s string) string {
	if s == "" {
		return s
	}
	if strings.IndexByte(s, '!') >= 0 {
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
		out = secretFlagRe.ReplaceAllString(out, "${1}${2}${3}[REDACTED]")
		out = secretAttachedRe.ReplaceAllStringFunc(out, func(match string) string {
			leading := ""
			tok := match
			if len(tok) > 0 && tok[0] != '-' {
				leading = tok[:1]
				tok = tok[1:]
			}
			// -p=... was already handled by secretFlagRe.
			if len(tok) >= 3 && tok[2] == '=' {
				return match
			}
			flagPart := tok
			if eq := strings.IndexByte(tok, '='); eq >= 0 {
				flagPart = tok[:eq]
			}
			if len(flagPart) > 2 && isKnownMultiCharFlag(flagPart) {
				return match
			}
			return leading + tok[:2] + "[REDACTED]"
		})
	}
	if (strings.IndexByte(out, ':') >= 0 || strings.IndexByte(out, '=') >= 0) && hasSecretKVStem(out) {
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

// hasSecretKVStem checks whether s contains any ASCII case-insensitive stem
// present across every keyword branch of secretKVRe.
func hasSecretKVStem(s string) bool {
	return containsFoldASCII(s, "pass") ||
		containsFoldASCII(s, "pwd") ||
		containsFoldASCII(s, "secret") ||
		containsFoldASCII(s, "token") ||
		containsFoldASCII(s, "key") ||
		containsFoldASCII(s, "auth") ||
		containsFoldASCII(s, "community") ||
		containsFoldASCII(s, "webhook") ||
		containsFoldASCII(s, "bearer")
}

func hasFlagDash(s string) bool {
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '-' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\n' || s[i-1] == '\r' || s[i-1] == '\f') {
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
