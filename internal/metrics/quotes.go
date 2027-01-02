package metrics

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

const (
	maxKeptQuotes = 16
	lostQuote     = '\n'
)

var (
	reQuotePrefix = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:[NnXxBb]|_[a-z][a-z0-9]*)$`)
	rePHPEntry    = regexp.MustCompile(`^(?:\[\d{2,4}-|PHP [A-Z])`)
	reSlowEntry   = regexp.MustCompile(`^# (?:Time|User@Host): `)
)

func maskQuoted(s string, paths, sql bool) string {
	if !strings.ContainsAny(s, `"'`) {
		return s
	}
	var b strings.Builder
	tried := 0
	for i := 0; i < len(s); {
		if !opensQuote(s, i, sql) {
			b.WriteByte(s[i])
			i++
			continue
		}
		from, to, next := quoteRange(s, i, sql)
		value := "<str>"
		if tried < maxKeptQuotes {
			tried++
			value = keptQuote(s[:i], s[i], s[from:to], paths, next > to)
		}
		b.WriteString(value)
		i = next
	}

	return b.String()
}

func opensQuote(s string, i int, sql bool) bool {
	switch s[i] {
	case '"':
		return true
	case '\'':
		return sql && afterSQLWord(s[:i]) || i == 0 || !wordByte(s[i-1]) || reQuotePrefix.MatchString(s[max(0, i-maxSecretLabel):i])
	}
	return false
}

func quoteRange(s string, i int, sql bool) (from, to, next int) {
	quote := s[i]
	if strings.HasSuffix(s[:i], " stderr: ") || strings.HasSuffix(s[:i], "Got error ") {
		if j := strings.LastIndex(s, `" while `); quote == '"' && j > i {
			return i + 1, j, j + 1
		}
		if j := strings.LastIndexByte(s, quote); j > i && (j+1 == len(s) || s[j+1] == ',') {
			return i + 1, j, j + 1
		}
		return i + 1, len(s), len(s)
	}
	if !sql && i+2 < len(s) && s[i+1] == quote && letterByte(s[i+2]) {
		if j := strings.Index(s[i+2:], s[i:i+2]); j >= 0 {
			return i + 2, i + 2 + j, i + 4 + j
		}
	}
	if j := quoteEnd(s, i+1, quote, sql); j >= 0 {
		return i + 1, j, j + 1
	}
	return i + 1, len(s), len(s)
}

func quoteEnd(s string, from int, quote byte, sql bool) int {
	for j := from; j < len(s); j++ {
		switch {
		case s[j] == '\\':
			j++
		case s[j] != quote:
		case sql && j+1 < len(s) && s[j+1] == quote:
			j++
		case sql:
			return j
		case j+1 == len(s):
			return j
		case j == from && letterByte(s[j+1]), wordByte(s[j+1]):
		case j > from && s[j+1] == quote:
			j++
		default:
			return j
		}
	}
	return -1
}

func letterByte(c byte) bool {
	return wordByte(c) || c >= 0x80
}

func keptQuote(before string, quote byte, inner string, paths, closed bool) string {
	if quote == '"' {
		if m := reRequestLine.FindStringSubmatch(inner); m != nil {
			out := `"` + m[1] + " " + RequestPath(m[2])
			if strings.Contains(inner, " HTTP/") {
				out += " HTTP/<n>"
			}
			return out + `"`
		}
	}
	if paths && closed {
		if path, ok := quotedPath(before, inner); ok {
			return string(quote) + path + string(quote)
		}
	}
	return "<str>"
}

func (l *logFile) entryStart() *regexp.Regexp {
	switch {
	case l.software == "php":
		return rePHPEntry
	case l.software == "mariadb" && l.kind == LogKindSlow:
		return reSlowEntry
	case l.software == "mariadb":
		return reMariaDBPrefix
	}
	return nil
}

func (l *logFile) outsideQuote(line []byte) ([]byte, bool) {
	start := l.entryStart()
	if start == nil {
		return line, true
	}
	if l.quote != 0 && !start.Match(line) {
		end := quoteEnd(string(line), 0, l.quote, l.kind == LogKindSlow)
		if end < 0 {
			return nil, false
		}
		line = append([]byte("''"), line[end+1:]...)
	}
	l.quote = openQuote(line, l.kind == LogKindSlow)

	return line, true
}

func openQuote(line []byte, sql bool) byte {
	if bytes.IndexByte(line, '\'') < 0 && bytes.IndexByte(line, '"') < 0 {
		return 0
	}
	s := string(line)
	for i := 0; i < len(s); {
		if !opensQuote(s, i, sql) {
			i++
			continue
		}
		_, to, next := quoteRange(s, i, sql)
		if next == to {
			return s[i]
		}
		i = next
	}
	return 0
}

var sqlWords = []string{"like", "rlike", "regexp", "binary", "in", "as", "by", "and", "or", "xor", "not", "select", "distinct", "value", "values", "set", "when", "then", "else", "case", "between", "interval", "where", "having", "div", "mod"}

func afterSQLWord(before string) bool {
	i := len(before)
	for i > 0 && len(before)-i < maxSecretLabel && wordByte(before[i-1]) {
		i--
	}
	return slices.Contains(sqlWords, strings.ToLower(before[i:]))
}
