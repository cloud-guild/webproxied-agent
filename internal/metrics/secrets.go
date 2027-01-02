package metrics

import (
	"regexp"
	"slices"
	"strings"
)

var (
	secretNames = []string{
		"password", "passwd", "pwd", "pass", "passphrase", "token", "secret", "apikey", "api_key", "api-key", "auth", "key", "credential", "credentials",
		"session", "sid", "sessid", "sessionid", "session_id", "session-id", "signature",
	}
	secretHints   = []string{"pass", "credential", "pwd", "token", "secret", "key", "authorization", "cookie", "sessid", "bearer"}
	reSecretPair  = regexp.MustCompile(`(?i)((?:` + secretWords + `)(?:\s*(?:=>|:)\s+|\s+=\s+)|(?:password|passphrase|token|secret|api[_-]?key):)[^\s"'<(;,&:>][^\s;,&]*`)
	reSecretEntry = regexp.MustCompile(`(?i)(\[[^\]]*(?:` + secretWords + `|(?:\b|_)pass\b|credentials?|sessid|cookie|authorization)[^\]]*\]\s*=>\s*)[^\s"'<].*$`)
	reSecretLine  = regexp.MustCompile(`(?i)((?:\b|_)(?:authorization|cookie|x-api-key|x-auth-token)\s*[:=]\s*)[^\s"'<:].*$`)
	reBearer      = regexp.MustCompile(`\b([Bb]earer|BEARER) +[^\s"'<&;,]*[0-9A-Z][^\s"'<&;,]*`)
	reNewPassword = regexp.MustCompile(`(temporary password is generated for [^:]*: ).*$`)
)

const (
	maxSecretName = 12
	secretWords   = `password|passwd|pwd|passphrase|token|secret|api[_-]?key|access[_-]?key|private[_-]?key`
)

func maskSecrets(s string) string {
	lower := strings.ToLower(s)
	hinted := slices.ContainsFunc(secretHints, func(hint string) bool { return strings.Contains(lower, hint) })
	if hinted {
		s = reNewPassword.ReplaceAllString(s, "$1<str>")
		s = reBearer.ReplaceAllString(s, "$1 <str>")
	}
	if strings.ContainsRune(s, '=') {
		s = maskAssigned(s)
	}
	if hinted {
		s = reSecretEntry.ReplaceAllString(s, "$1<str>")
		s = reSecretLine.ReplaceAllString(s, "$1<str>")
		s = reSecretPair.ReplaceAllStringFunc(s, func(m string) string {
			if strings.HasSuffix(m, ": YES)") || strings.HasSuffix(m, ": NO)") {
				return m
			}
			return reSecretPair.ReplaceAllString(m, "$1<str>")
		})
	}
	return s
}

func maskAssigned(s string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '=' || !secretName(s[last:i]) {
			continue
		}
		end := i + 1
		for end < len(s) && !strings.ContainsRune(" \t\r\n\v\f&;,", rune(s[end])) {
			end++
		}
		if end == i+1 || s[i+1] == '>' || s[i+1] == '"' || s[i+1] == '\'' {
			continue
		}
		b.WriteString(s[last : i+1])
		b.WriteString("<str>")
		last, i = end, end-1
	}
	b.WriteString(s[last:])

	return b.String()
}

func secretName(before string) bool {
	before = strings.ToLower(before[max(0, len(before)-maxSecretName):])
	for _, name := range secretNames {
		if strings.HasSuffix(before, name) {
			return true
		}
	}
	return false
}
