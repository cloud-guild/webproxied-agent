package metrics

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxSecretLabel   = 40
	minRandomRun     = 8
	minTempRun       = 6
	minMixedRun      = 20
	minHexRun        = 8
	minRandomChanges = 3
	minBase64        = 16
	maxShortHex      = 2
	maxKeptDigits    = 3
)

var (
	reSQL = regexp.MustCompile(`(?i)\bselect\b.+\bfrom\b|\b(?:insert|replace)\b.+\binto\b|\bupdate\b.+\bset\b|\bdelete\s+from\b` +
		`|\bwhere\b.+(?:=|\blike\b|\bin\b)|\bSQLSTATE\b|\bdatabase error\b|\bduplicate entry\b|\bSQL syntax\b`)
	reSecretLabel = regexp.MustCompile(`(?i)(?:pass(?:word|wd|phrase)?|pwd|token|secret|api[_ -]?key|credentials?|cookie|user(?:name)?|login)["']?\s*(?:\bis\b|[:=]>?)?\s*$`)
	reSessionID   = regexp.MustCompile(`\bsess_[A-Za-z0-9,-]{15,}[A-Za-z0-9-]`)
	reUserDir     = regexp.MustCompile(`((?:^|/)(?:home\d*|Users)|^/var/(?:spool/)?mail|^/var/spool/cron(?:/crontabs|/tabs)?)/[^/]+`)
	reTilde       = regexp.MustCompile(`/~[^/]+`)
	reTempDir     = regexp.MustCompile(`^(?:tmp|temp|shm|.+[_-](?:tmp|temp))$`)
	reTempPHP     = regexp.MustCompile(`^php[A-Za-z0-9]{6}$`)
	reShortHex    = regexp.MustCompile(`^[0-9A-Fa-f]{1,2}$`)
	reRun         = regexp.MustCompile(`[A-Za-z0-9]+`)
	reLongDigits  = regexp.MustCompile(`\d{4,}`)
	reBase64      = regexp.MustCompile(`^[A-Za-z0-9+/]+$`)
	reExtension   = regexp.MustCompile(`\.[A-Za-z0-9]{1,5}$`)
)

func quotedPath(before, inner string) (string, bool) {
	path, _, query := strings.Cut(inner, "?")
	if !absolutePath(path) || base64Like(path) {
		return "", false
	}
	if reSecretLabel.MatchString(before[max(0, len(before)-maxSecretLabel):]) {
		return "", false
	}
	path = maskPath(path)
	if query {
		path += "?<query>"
	}
	return path, true
}

func absolutePath(s string) bool {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.Contains(s, "://") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || (r >= 0x7f && r <= 0xa0) || r == 0x3000 || strings.ContainsRune("\"'`\\=;|&$^*", r)
	})
}

func base64Like(s string) bool {
	return len(s) >= minBase64 && reBase64.MatchString(s) && strings.ContainsAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") &&
		strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(s, "0123456789") &&
		!slices.ContainsFunc(strings.Split(s, "/"), reTempDir.MatchString)
}

func maskPath(path string) string {
	path = reUserDir.ReplaceAllString(path, "$1/<user>")
	path = reTilde.ReplaceAllString(path, "/~<user>")
	path = maskUUID(maskEmail(path))
	path = replaceBounded(reIPv6, path, true, ipv6)
	path = replaceBounded(reIPv4, path, true, func(string) string { return "<ip>" })

	var raw, out []string
	temp := false
	for _, segment := range strings.Split(path, "/") {
		masked := maskSegment(segment, temp)
		if strings.HasPrefix(masked, "<hex>") || strings.HasPrefix(masked, "<uuid>") {
			for len(raw) > 0 && reShortHex.MatchString(raw[len(raw)-1]) {
				raw, out = raw[:len(raw)-1], out[:len(out)-1]
			}
		}
		raw, out = append(raw, segment), append(out, masked)
		temp = temp || reTempDir.MatchString(segment)
	}
	return maskNumbers(strings.Join(out, "/"))
}

func maskSegment(s string, temp bool) string {
	ext := reExtension.FindString(s)
	switch {
	case strings.HasPrefix(s, "sess_"):
		return "sess_<str>"
	case strings.HasPrefix(s, "#sql"):
		return "#sql<str>" + ext
	case strings.Contains(s, "%") || strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }):
		return "<str>" + ext
	}
	s = maskHex(maskToken(s))

	idx := reRun.FindAllStringIndex(s, -1)
	var b strings.Builder
	last := 0
	for _, m := range idx {
		suffix := m[1] == len(s) && m[0] > 0 && (s[m[0]-1] == '.' || s[m[0]-1] == '-')
		b.WriteString(s[last:m[0]])
		b.WriteString(maskRun(s[m[0]:m[1]], temp, suffix))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func maskRun(s string, temp, suffix bool) string {
	if temp && reTempPHP.MatchString(s) {
		return "php<str>"
	}
	var upper, lower, digit, hex, inner, changes int
	for i := 0; i < len(s); i++ {
		switch class := byteClass(s[i]); class {
		case 'U':
			upper++
			if i > 0 {
				inner++
			}
		case 'l':
			lower++
		default:
			digit++
		}
		if isDigit(s[i]) || (s[i]|0x20 >= 'a' && s[i]|0x20 <= 'f') {
			hex++
		}
		if i > 0 && byteClass(s[i]) != byteClass(s[i-1]) && !(byteClass(s[i-1]) == 'U' && byteClass(s[i]) == 'l') {
			changes++
		}
	}
	letters, all := upper+lower, upper > 0 && lower > 0 && digit > 0
	switch {
	case hex == len(s) && letters > 0 && (len(s) >= minHexRun && digit > 0 || len(s) >= 2*minHexRun):
		return "<hex>"
	case all && len(s) >= minRandomRun && changes >= minRandomChanges,
		all && suffix && len(s) == minTempRun,
		digit > 0 && letters > 0 && len(s) >= minMixedRun,
		temp && len(s) >= minTempRun && (digit > 0 && letters > 0 || inner > 0 && lower > 0):
		return "<str>"
	}
	return reLongDigits.ReplaceAllString(s, "<n>")
}

func byteClass(c byte) byte {
	switch {
	case c >= 'A' && c <= 'Z':
		return 'U'
	case c >= 'a' && c <= 'z':
		return 'l'
	}
	return '0'
}

func errno(s string, from, to int) bool {
	return to-from <= maxKeptDigits && from > 0 && s[from-1] == '(' && strings.IndexByte(s[from:to], '.') < 0 &&
		strings.HasPrefix(s[to:], ": ") && to+2 < len(s) && byteClass(s[to+2]) != '0' && wordByte(s[to+2])
}
