package metrics

// ログの行を、伏せた型（template）にして数える（ログ監視の第3段階。AIログ分析に使う）。
//
// 型は、日時・IPアドレス・メールアドレス・URL・クエリ文字列・UUID・16進数の長い列・数字の並び・引用符の中の値（エラーログの絶対パスを除く。paths.go）・ユーザー名・
// パスワードなどの値を、<time>・<ip>・<email>・<url>・<query>・<uuid>・<hex>・<n>・<str>・<user>・<host>・<mac> に置き換えたもの。
// アクセスログは、型の代わりに、メソッド・パス（クエリ文字列を除き、数字の並びなどを伏せる）・状態のコードの区分ごとに数える。
// IPアドレス・User-Agent は、アクセスログの上位だけを送る（clients.go）。

import (
	"bytes"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// maxPatterns は、送る型・リクエストの数（多いものから）。
	maxPatterns = 20
	// maxPatternKeys は、窓の中で数える、型・リクエストの種類の上限（超えたら、少ないものを捨てて空ける）。
	maxPatternKeys = 500
	// maxTemplate は、型の長さの上限（文字）。
	maxTemplate = 500
	// maxTemplateInput は、型にする行の長さの上限（バイト。超えた分は見ない）。
	maxTemplateInput = 2000
	// maxRequestPath は、リクエストのパスの長さの上限（バイト）。
	maxRequestPath = 300
	// maxTemplateLines は、1回の集計で、1つのログから型にする行の数の上限（ログがあふれたときに、集計の時間を限る。件数はすべて数える）。
	maxTemplateLines = 20000
)

// templateBudget・totalTemplateBudget は、1回の集計で、行を型（アクセスログではリクエスト）にする時間の、1つのログと、すべてのログの上限（すべての上限に達しても、どのログも minTemplateBudget までは型にする。超えたら、次の集計まで型にしない。件数はすべて数える）。
var (
	templateBudget      = 2 * time.Second
	totalTemplateBudget = 5 * time.Second
	minTemplateBudget   = 50 * time.Millisecond
)

// Pattern は、窓の中の、エラーログなどの型ごとの件数（metrics.logs[].patterns）。
type Pattern struct {
	Template string `json:"template"`
	// Level は、重大度（分からなければ null）。
	Level *string `json:"level"`
	Count uint64  `json:"count"`
}

// Request は、窓の中の、アクセスログのリクエストごとの件数（metrics.logs[].top_requests）。
type Request struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	StatusClass string `json:"status_class"`
	Count       uint64 `json:"count"`
}

// counter は、型（またはリクエスト）ごとの件数。種類が上限を超えたら、1回だけのものを、それでも半分より多く残れば、少ない方の半分を捨てる。
type counter map[string]uint64

func (c counter) add(key string) {
	if _, ok := c[key]; ok {
		c[key]++
		return
	}
	if len(c) >= maxPatternKeys {
		for k, n := range c {
			if n <= 1 {
				delete(c, k)
			}
		}
		if len(c) > maxPatternKeys/2 {
			c.halve()
		}
	}
	c[key] = 1
}

func (c counter) halve() int {
	keys := c.top(len(c))
	dropped := keys[len(keys)/2:]
	for _, k := range dropped {
		delete(c, k)
	}
	return len(dropped)
}

// top は、多いものから n 件（同じ件数なら、キーの順）。
func (c counter) top(n int) []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if c[keys[i]] != c[keys[j]] {
			return c[keys[i]] > c[keys[j]]
		}
		return keys[i] < keys[j]
	})

	return keys[:min(n, len(keys))]
}

// patternsJSON は、送る型（多いものから最大20件。数えていなくても空の配列）。
func (l *logFile) patternsJSON() *[]Pattern {
	out := []Pattern{}
	for _, key := range l.patterns.top(maxPatterns) {
		level, template, _ := strings.Cut(key, "\x00")
		p := Pattern{Template: template, Count: l.patterns[key]}
		if level != "" {
			p.Level = &level
		}
		out = append(out, p)
	}

	return &out
}

// requestsJSON は、送るリクエスト（多いものから最大20件。数えていなくても空の配列）。
func (l *logFile) requestsJSON() *[]Request {
	out := l.requests.requests(maxPatterns)
	return &out
}

func (c counter) requests(n int) []Request {
	out := []Request{}
	for _, key := range c.top(n) {
		parts := strings.SplitN(key, "\x00", 3)
		out = append(out, Request{Method: parts[0], Path: parts[1], StatusClass: parts[2], Count: c[key]})
	}
	return out
}

// ---- アクセスログ ----

// countRequest は、アクセスログの1行の、メソッド・パス・状態のコードの区分を数え、数えたキーを返す（2xx〜5xx だけ。ほかと、時間の上限を超えた後は空）。
func (l *logFile) countRequest(line []byte, status int) string {
	if status < 200 || status > 599 || l.budget <= 0 {
		return ""
	}
	start := time.Now()
	defer func() { l.budget -= time.Since(start) }()
	method, path := parseRequest(line)
	if l.requests == nil {
		l.requests = counter{}
	}
	key := method + "\x00" + path + "\x00" + string(rune('0'+status/100)) + "xx"
	l.requests.add(key)
	return key
}

// parseRequest は、combined（common）形式の行の、リクエストの行（"GET /path?q HTTP/1.1"）から、メソッドと、伏せたパスを読む。
// 読めなければ "-"（リクエストの行が無い・壊れている）。
func parseRequest(line []byte) (string, string) {
	i := bytes.Index(line, []byte(`] "`))
	if i < 0 {
		return "-", "-"
	}
	rest := line[i+3:]
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return "-", "-"
	}
	fields := strings.Fields(string(rest[:end]))
	if len(fields) < 2 || len(fields) > 3 || !validMethod(fields[0]) {
		return "-", "-"
	}

	return fields[0], RequestPath(fields[1])
}

// validMethod は、メソッドらしいか（大文字の英字、16文字まで）。
func validMethod(s string) bool {
	if len(s) == 0 || len(s) > 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}

	return true
}

// RequestPath は、リクエストのパスを伏せる（クエリ文字列を除き、メールアドレス・UUID・トークンらしい長い英数字・16進数の長い列・数字の並びを伏せる）。
// パスでないもの（プロキシとしての http://… など）は <url>。
func RequestPath(target string) string {
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	if !strings.HasPrefix(target, "/") {
		if target == "*" {
			return target
		}
		return "<url>"
	}
	if len(target) > maxTemplateInput {
		target = target[:strings.LastIndexByte(target[:maxTemplateInput], '/')+1]
	}
	target = strings.ToValidUTF8(target, "?")
	target = maskEmail(target)
	target = maskUUID(target)
	target = maskToken(target)
	target = maskRuns(target)
	target = maskNumbers(target)
	if len(target) > maxRequestPath {
		target = strings.ToValidUTF8(target[:maxRequestPath], "")
		if i := strings.LastIndexByte(target, '<'); i >= 0 && !strings.ContainsRune(target[i:], '>') {
			target = target[:i]
		}
	}

	return target
}

const minTokenPart = 8

func maskRuns(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range reRun.FindAllStringIndex(s, -1) {
		run := s[m[0]:m[1]]
		digits, letters := strings.ContainsAny(run, "0123456789"), strings.ContainsFunc(run, func(r rune) bool { return r > '9' })
		mask := ""
		switch {
		case digits && letters && len(run) >= minHexRun && !strings.ContainsFunc(run, notHex):
			mask = "<hex>"
		case digits && letters && len(run) >= minMixedRun:
			mask = "<str>"
		case digits && letters && reLongDigits.MatchString(run):
			mask = reLongDigits.ReplaceAllString(run, "<n>")
		case digits && !letters && m[0] > 0 && s[m[0]-1] == '_' && len(run) > maxKeptDigits:
			mask = "<n>"
		default:
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(mask)
		last = m[1]
	}
	b.WriteString(s[last:])

	return b.String()
}

func notHex(r rune) bool {
	return !(r >= '0' && r <= '9' || r|0x20 >= 'a' && r|0x20 <= 'f')
}

func maskToken(s string) string {
	return reToken.ReplaceAllStringFunc(s, func(m string) string {
		for _, part := range strings.FieldsFunc(m, func(r rune) bool { return r == '-' || r == '_' }) {
			if len(part) >= minTokenPart && strings.ContainsAny(part, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") &&
				strings.ContainsAny(part, "abcdefghijklmnopqrstuvwxyz") && strings.ContainsAny(part, "0123456789") {
				return "<str>"
			}
		}
		return m
	})
}

// ---- エラーログなど ----

// countPattern は、アクセスログ以外の1行を、型にして数える（前の行から続く引用符の中だけの行は、数えない）。
func (l *logFile) countPattern(line []byte) {
	if l.budget <= 0 {
		l.quote = lostQuote
		return
	}
	start := time.Now()
	defer func() { l.budget -= time.Since(start) }()
	line, ok := l.outsideQuote(line)
	if !ok || l.templated >= maxTemplateLines {
		return
	}
	level, msg, ok := l.message(line)
	if !ok {
		return
	}
	l.templated++
	users := l.kind == LogKindAuth || l.kind == LogKindSystem
	template := Template(msg, users, !users && l.kind != LogKindSlow && level != "", l.kind == LogKindSlow)
	if template == "" {
		return
	}
	if l.patterns == nil {
		l.patterns = counter{}
	}
	l.patterns.add(level + "\x00" + template)
}

var (
	// reSyslogPrefix は、syslog・messages・journald（short-iso）の行の、日時とホスト名。
	reSyslogPrefix = regexp.MustCompile(`^(?:[A-Z][a-z]{2} +\d{1,2} \d{2}:\d{2}:\d{2}|\d{4}-\d{2}-\d{2}T\S+) \S+ `)
	// reMariaDBPrefix は、MariaDB・MySQL のエラーログの行の、日時とスレッドの番号。
	reMariaDBPrefix = regexp.MustCompile(`^(?:\d{4}-\d{2}-\d{2}(?:T| +)[\d:.]+(?:Z|[+-]\d{2}:\d{2})?|\d{6} +\d{1,2}:\d{2}:\d{2}) +(?:\d+ +)?`)
	reMariaDBLevel  = regexp.MustCompile(`^\[(Note|Warning|ERROR|System)\] `)
	// reNginxIDs は、nginx のエラーログの、プロセスの番号と接続の番号（1234#1234: *5 ）。
	reNginxIDs = regexp.MustCompile(`^\d+#\d+: (?:\*\d+ )?`)
	phpLevels  = []struct{ prefix, level string }{
		{"PHP Fatal error", "fatal"}, {"PHP Catchable fatal error", "fatal"}, {"PHP Recoverable fatal error", "fatal"},
		{"PHP Parse error", "parse"}, {"PHP Warning", "warning"}, {"PHP Notice", "notice"}, {"PHP Deprecated", "deprecated"},
	}
	fpmLevels = []string{"ALERT", "ERROR", "WARNING", "NOTICE", "DEBUG"}
)

// message は、行から、重大度（分からなければ空）と、日時などの前置きを除いたメッセージを読む。数えない行は false。
func (l *logFile) message(line []byte) (string, string, bool) {
	s := string(head(line, maxTemplateInput))
	switch {
	case l.software == "php":
		s = stripBracket(s)
		for _, p := range phpLevels {
			if strings.HasPrefix(s, p.prefix) {
				return p.level, s, true
			}
		}
		return "", s, true
	case l.software == "php-fpm" && l.kind == LogKindError:
		s = stripBracket(s)
		for _, level := range fpmLevels {
			if strings.HasPrefix(s, level+":") {
				return strings.ToLower(level), strings.TrimSpace(s[len(level)+1:]), true
			}
		}
		return "", s, true
	case l.software == "php-fpm" && l.kind == LogKindSlow:
		return "", stripBracket(s), true
	case l.software == "mariadb" && l.kind == LogKindError:
		s = reMariaDBPrefix.ReplaceAllString(s, "")
		if m := reMariaDBLevel.FindStringSubmatch(s); m != nil {
			return strings.ToLower(m[1]), s[len(m[0]):], true
		}
		return "", s, true
	case l.software == "mariadb" && l.kind == LogKindSlow:
		// 1件ごとの見出し（# Time・# User@Host・# Query_time）・SET timestamp・use は数えない（クエリの行だけ）
		t := strings.TrimSpace(s)
		lower := strings.ToLower(t)
		if strings.HasPrefix(t, "#") || strings.HasPrefix(lower, "set timestamp=") || strings.HasPrefix(lower, "use ") ||
			strings.Contains(t, ", Version: ") || strings.HasPrefix(t, "Tcp port:") || strings.HasPrefix(t, "Time ") {
			return "", "", false
		}
		return "", t, true
	case l.kind == LogKindSystem || l.kind == LogKindAuth:
		return "", reSyslogPrefix.ReplaceAllString(s, ""), true
	default:
		// nginx・Apache のエラーログ。重大度の無い行（続きの行など）は数えない
		e, ok := ParseErrorLine(line)
		if !ok {
			return "", "", false
		}
		if i := strings.IndexByte(s, '['); i >= 0 && i <= 64 {
			s = s[i:]
		}
		for range 4 {
			if !strings.HasPrefix(s, "[") || strings.HasPrefix(s, "[client ") || strings.HasPrefix(s, "[remote ") {
				break
			}
			s = stripBracket(s)
		}
		s = reNginxIDs.ReplaceAllString(s, "")
		return e.Level, s, true
	}
}

// stripBracket は、先頭の [ ] （日時など）を除く。
func stripBracket(s string) string {
	if !strings.HasPrefix(s, "[") {
		return s
	}
	i := strings.IndexByte(s, ']')
	if i < 0 || i > 64 {
		return s
	}

	return strings.TrimLeft(s[i+1:], " ")
}

var (
	reTime = regexp.MustCompile(`\d{4}[-/]\d{2}[-/]\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?` +
		`|\d{1,2}[-/ ](?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)[-/ ]\d{4}(?:[: ]\d{2}:\d{2}:\d{2}(?:\.\d+)?)?` +
		`|(?:(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) )?(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) +\d{1,2} \d{2}:\d{2}:\d{2}(?:\.\d+)?(?: \d{4})?` +
		`|\d{1,2}:\d{2}:\d{2}(?:\.\d+)?`)
	reRequestLine = regexp.MustCompile(`^(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|TRACE|CONNECT|PROPFIND|PURGE) (\S+)(?: HTTP/[\d.]+)?$`)
	reURL         = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>,]+`)
	reEmail       = regexp.MustCompile(`[A-Za-z0-9._%+-]+(?:@|%40)[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	reQuery       = regexp.MustCompile(`\?[^\s"'<>]+`)
	reCommand     = regexp.MustCompile(`\b(COMMAND=|CMD \().*$`)
	reHome        = regexp.MustCompile(`/home/[^/\s"']+`)
	reServer      = regexp.MustCompile(`\bserver: [^\s,]+`)
	reToken       = regexp.MustCompile(`[A-Za-z0-9_-]{20,}`)
	reUUID        = regexp.MustCompile(`[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`)
	reMAC         = regexp.MustCompile(`[0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2}){5,}`)
	reIPv6        = regexp.MustCompile(`[0-9A-Fa-f]*:[0-9A-Fa-f]*:[0-9A-Fa-f:.]*`)
	reIPv4        = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}(?::\d{1,5})?`)
	reHex         = regexp.MustCompile(`0[xX][0-9A-Fa-f]+|[0-9A-Fa-f]{8,}`)
	reNumber      = regexp.MustCompile(`\d+(?:\.\d+)*`)
	reList        = regexp.MustCompile(`(<n>|<str>)(?:\s*,\s*(?:<n>|<str>))+`)
	reSpaces      = regexp.MustCompile(`\s+`)
)

// Template は、ログのメッセージを、伏せた型にする（最大500文字）。users なら、ユーザー名も伏せる（システム・認証のログ）。
// paths なら、引用符の中の絶対パスを、伏せて残す（SQL を含む行を除く）。sql なら、語の直後の ' も引用符とみなす（スロークエリのログ）。
func Template(msg string, users, paths, sql bool) string {
	s := strings.ToValidUTF8(msg, "?")
	if len(s) > maxTemplateInput {
		s = strings.ToValidUTF8(s[:maxTemplateInput], "")
	}

	// 値をまるごと伏せるもの（パスワード・コマンド・ユーザー名）を先に
	paths = paths && (strings.Contains(s, `"/`) || strings.Contains(s, "'/")) && !reSQL.MatchString(s)
	s = maskQuoted(s, paths, sql)
	s = maskSecrets(s)
	if strings.Contains(s, "COMMAND=") || strings.Contains(s, "CMD (") {
		s = reCommand.ReplaceAllString(s, "$1<str>")
	}
	if users {
		s = maskUsers(s)
	}
	if strings.Contains(s, "sess_") {
		s = reSessionID.ReplaceAllString(s, "sess_<str>")
	}
	if strings.Contains(s, "/home/") {
		s = reHome.ReplaceAllString(s, "/home/<user>")
	}

	if strings.Contains(s, "://") {
		s = reURL.ReplaceAllString(s, "<url>")
	}
	s = maskEmail(s)
	if strings.Contains(s, "server: ") {
		s = reServer.ReplaceAllString(s, "server: <host>")
	}
	if strings.ContainsRune(s, '?') {
		s = maskQuery(s)
	}
	if strings.ContainsRune(s, ':') {
		s = reMAC.ReplaceAllString(s, "<mac>")
	}
	if maybeTime(s) {
		s = reTime.ReplaceAllString(s, "<time>")
	}
	s = maskUUID(s)
	if strings.ContainsRune(s, ':') {
		s = reMAC.ReplaceAllString(s, "<mac>")
		s = replaceBounded(reIPv6, s, true, ipv6)
	}
	s = replaceBounded(reIPv4, s, true, func(string) string { return "<ip>" })
	s = maskHex(s)
	if users {
		s = maskNumbers(s)
	} else {
		s = maskNumbersExcept(s, errno)
	}
	if strings.Contains(s, ">,") || strings.Contains(s, "> ,") {
		s = reList.ReplaceAllString(s, "$1, ...")
	}
	s = strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))

	if utf8.RuneCountInString(s) > maxTemplate {
		s = string([]rune(s)[:maxTemplate])
	}

	return s
}

// maybeTime は、日時がありそうか（数字・区切り（: - /）・数字の並びがあるか。重い日時の置き換えを、要るときだけにする）。
func maybeTime(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if isDigit(s[i]) && (s[i+1] == ':' || s[i+1] == '-' || s[i+1] == '/') && isDigit(s[i+2]) {
			return true
		}
	}

	return false
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// ipv6 は、IPv6 のアドレスなら <ip>（後ろの : などは残す）。そうでなければ、そのまま。
func ipv6(s string) string {
	trimmed := strings.TrimRight(s, ":.")
	if a, err := netip.ParseAddr(trimmed); err == nil && a.Is6() {
		return "<ip>" + s[len(trimmed):]
	}

	return s
}

func maskEmail(s string) string {
	if !strings.ContainsRune(s, '@') && !strings.Contains(s, "%40") {
		return s
	}

	return reEmail.ReplaceAllString(s, "<email>")
}

func maskUUID(s string) string {
	if !strings.ContainsRune(s, '-') {
		return s
	}

	return reUUID.ReplaceAllString(s, "<uuid>")
}

// maskQuery は、パスなどの後のクエリ文字列（?a=b）を伏せる（? の前が空白なら、文の ? なので残す）。
func maskQuery(s string) string {
	idx := reQuery.FindAllStringIndex(s, -1)
	if idx == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		if m[0] == 0 || s[m[0]-1] == ' ' {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString("?<query>")
		last = m[1]
	}
	b.WriteString(s[last:])

	return b.String()
}

// maskHex は、0x… と、数字と英字（a〜f）の両方を含む8文字以上の16進数の列を伏せる。
func maskHex(s string) string {
	return replaceBounded(reHex, s, true, func(m string) string {
		if strings.HasPrefix(m, "0x") || strings.HasPrefix(m, "0X") {
			return "<hex>"
		}
		if strings.ContainsAny(m, "0123456789") && strings.ContainsAny(m, "abcdefABCDEF") {
			return "<hex>"
		}
		return m
	})
}

// maskNumbers は、数字の並び（1.2.3 のような版も）を伏せる。英字の後に続く数字（AH01075・php8 など）と、
// 大文字の後の - に続く番号（MySQL の MY-010119 などのエラーの番号）は残す。
func maskNumbers(s string) string {
	return maskNumbersExcept(s, func(string, int, int) bool { return false })
}

func maskNumbersExcept(s string, keep func(s string, from, to int) bool) string {
	idx := reNumber.FindAllStringIndex(s, -1)
	if idx == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		if (m[0] > 0 && wordByte(s[m[0]-1])) || errorCode(s[:m[0]]) || keep(s, m[0], m[1]) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString("<n>")
		last = m[1]
	}
	b.WriteString(s[last:])

	return b.String()
}

// errorCode は、before が「大文字2文字以上と -」で終わるか（MY-・ER- などのエラーの番号の前置き）。
func errorCode(before string) bool {
	t, ok := strings.CutSuffix(before, "-")
	if !ok {
		return false
	}
	n := 0
	for n < len(t) && t[len(t)-1-n] >= 'A' && t[len(t)-1-n] <= 'Z' {
		n++
	}

	return n >= 2 && (n == len(t) || !wordByte(t[len(t)-1-n]))
}

// replaceBounded は、語の途中でない（前が英数字・_ でない。right なら、後ろも）ものだけを置き換える。
func replaceBounded(re *regexp.Regexp, s string, right bool, repl func(string) string) string {
	idx := re.FindAllStringIndex(s, -1)
	if idx == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		if (m[0] > 0 && wordByte(s[m[0]-1])) || (right && m[1] < len(s) && wordByte(s[m[1]])) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(repl(s[m[0]:m[1]]))
		last = m[1]
	}
	b.WriteString(s[last:])

	return b.String()
}

func wordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
