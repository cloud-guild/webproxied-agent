package metrics

// ログ（アクセスログ・エラーログ）の行を数える。ログの本文は送らず、件数だけを送る。

import (
	"bytes"
	"errors"
	"io/fs"
	"time"
)

// ログの種類
const (
	LogKindAccess = "access"
	LogKindError  = "error"
	// LogKindSlow は、php-fpm の slowlog・MariaDB のスロークエリログ。
	LogKindSlow = "slow"
	// LogKindSystem は、syslog・messages（journald なら、カーネルと systemd の記録）。
	LogKindSystem = "system"
	// LogKindAuth は、auth.log・secure（journald なら、auth・authpriv の記録）。
	LogKindAuth = "auth"
)

// JournalPath は、journald から読むシステムのログの path（固定の文字列）。
const JournalPath = "journald"

// countKinds は、数えられるソフトウェアと種類（ソフトウェアの無い指定は、古いアプリの access_logs と、第1段階の形）。
var countKinds = map[string][]string{
	"":        {LogKindAccess, LogKindError},
	"nginx":   {LogKindAccess, LogKindError},
	"apache":  {LogKindAccess, LogKindError},
	"php":     {LogKindError},
	"php-fpm": {LogKindError, LogKindSlow},
	"mariadb": {LogKindError, LogKindSlow},
	"system":  {LogKindSystem, LogKindAuth},
}

// webServer は、nginx・Apache のログか（ソフトウェアの無い指定は、第1段階の nginx・Apache のログ）。
func webServer(software string) bool {
	return software == "" || software == "nginx" || software == "apache"
}

// countable は、数えられるソフトウェアと種類か。
func countable(software, kind string) bool {
	for _, k := range countKinds[software] {
		if k == kind {
			return true
		}
	}

	return false
}

// LogSpec は、アプリが指定したログ（応答の logs）。
type LogSpec struct {
	Path     string `json:"path"`
	Software string `json:"software"`
	Kind     string `json:"kind"`
	// Format は、アクセスログの形式（エラーログでは使わない）。
	Format string `json:"format"`
}

// Log は、1つのログの、前回の送信から後に追記された行の件数（metrics.logs）。
type Log struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
	// WindowStart は、数え始めた時刻（送信に失敗したら、次の送信で同じ時刻から合わせて送る）。
	WindowStart   time.Time `json:"window_start"`
	WindowSeconds int64     `json:"window_seconds"`
	Readable      bool      `json:"readable"`
	// Error は、読めなかったときだけ（permission_denied:<パス>・not_found:<パス>・not_allowed:<パス>・unsupported_format:<パス>・read_error:<パス>）。
	Error *string `json:"error"`
	// Counts は、ソフトウェアと種類ごとの件数（AccessCounts・ErrorCounts など）。
	Counts any `json:"counts"`
	// Patterns は、アクセスログ以外の、伏せた型ごとの件数（多いものから最大20件）。
	Patterns *[]Pattern `json:"patterns,omitempty"`
	// TopRequests は、アクセスログの、リクエストごとの件数（多いものから最大20件）。
	TopRequests   *[]Request   `json:"top_requests,omitempty"`
	TopClients    *[]Client    `json:"top_clients,omitempty"`
	TopUserAgents *[]UserAgent `json:"top_user_agents,omitempty"`
}

// AccessCounts は、アクセスログの件数。
type AccessCounts struct {
	Total     uint64 `json:"total"`
	Status4xx uint64 `json:"status_4xx"`
	Status5xx uint64 `json:"status_5xx"`
}

// ErrorCounts は、エラーログの重大度ごとの件数と、決まった問題の件数（重大度に関係なく数える）。
type ErrorCounts struct {
	Emerg            uint64 `json:"emerg"`
	Alert            uint64 `json:"alert"`
	Crit             uint64 `json:"crit"`
	Error            uint64 `json:"error"`
	Warn             uint64 `json:"warn"`
	UpstreamTimeout  uint64 `json:"upstream_timeout"`
	UpstreamFailed   uint64 `json:"upstream_failed"`
	TooManyOpenFiles uint64 `json:"too_many_open_files"`
}

// logFile.counts の並び
const (
	accessTotal = iota
	access4xx
	access5xx
)

const (
	errEmerg = iota
	errAlert
	errCrit
	errError
	errWarn
	errUpstreamTimeout
	errUpstreamFailed
	errTooManyOpenFiles
	numCounts
)

// countLine は、1行を数える（ソフトウェアと種類ごとの数え方）。
func (l *logFile) countLine(line []byte) {
	// WebProxied 自身のアクセスで出た nginx・Apache のエラーは、件数にも、型にも数えない
	if l.kind == LogKindError && webServer(l.software) && l.exclude.matchError(line) {
		return
	}
	if l.kind != LogKindAccess {
		l.countPattern(line)
	}
	switch {
	case l.kind == LogKindAccess:
		status, ok := ParseStatus(line)
		if !ok {
			l.unparsed++
			return
		}
		l.parsed = true
		// WebProxied 自身のアクセスは、件数にも、多いリクエストにも数えない
		if l.exclude.match(line) {
			return
		}
		l.counts[accessTotal]++
		switch {
		case status >= 400 && status <= 499:
			l.counts[access4xx]++
		case status >= 500 && status <= 599:
			l.counts[access5xx]++
		}
		l.countClient(line, status, l.countRequest(line, status))
		return
	case l.software == "php":
		l.countPHP(line)
	case l.software == "php-fpm" && l.kind == LogKindError:
		l.countFPM(line)
	case l.software == "php-fpm" && l.kind == LogKindSlow:
		l.countFPMSlow(line)
	case l.software == "mariadb" && l.kind == LogKindError:
		l.countMariaDB(line)
	case l.software == "mariadb" && l.kind == LogKindSlow:
		l.countMariaDBSlow(line)
	case l.kind == LogKindSystem:
		l.countSystem(line)
	case l.kind == LogKindAuth:
		l.countAuth(line)
	default:
		l.countWebError(line)
	}
}

// countWebError は、nginx・Apache のエラーログの1行を数える。
func (l *logFile) countWebError(line []byte) {
	e, ok := ParseErrorLine(line)
	if !ok {
		return
	}
	if i, ok := levelIndex[e.Level]; ok {
		l.counts[i]++
	}
	if e.UpstreamTimeout {
		l.counts[errUpstreamTimeout]++
	}
	if e.UpstreamFailed {
		l.counts[errUpstreamFailed]++
	}
	if e.TooManyOpenFiles {
		l.counts[errTooManyOpenFiles]++
	}
}

var levelIndex = map[string]int{"emerg": errEmerg, "alert": errAlert, "crit": errCrit, "error": errError, "warn": errWarn}

// errorLevels は、エラーログの重大度（nginx・Apache）。これを持つ行だけを、1件の記録として数える（続きの行は数えない）。
var errorLevels = map[string]bool{
	"emerg": true, "alert": true, "crit": true, "error": true, "warn": true, "notice": true, "info": true, "debug": true,
	"trace1": true, "trace2": true, "trace3": true, "trace4": true, "trace5": true, "trace6": true, "trace7": true, "trace8": true,
}

// ErrorLine は、エラーログの1行から読んだもの。
type ErrorLine struct {
	Level            string
	UpstreamTimeout  bool
	UpstreamFailed   bool
	TooManyOpenFiles bool
}

var (
	// upstreamTimeouts は、上流（php-fpm・アプリのサーバー）が時間内に応えなかったとき。
	upstreamTimeouts = [][]byte{
		[]byte("upstream timed out"),                // nginx
		[]byte("the timeout specified has expired"), // Apache（APR の 70007）
	}
	// nginxUpstreamFailures は、nginx で上流につながらなかった・切れたとき（upstream を含む行だけ）。
	nginxUpstreamFailures = [][]byte{
		[]byte("connect() failed"), []byte("connect() to"), []byte("no live upstreams"),
		[]byte("prematurely closed connection"), []byte("recv() failed"), []byte("connection refused"), []byte("connection reset by peer"),
	}
	// apacheUpstreamFailures は、Apache（mod_proxy・proxy_fcgi）で上流につながらなかった・切れたとき。
	apacheUpstreamFailures = [][]byte{
		[]byte("failed to make connection to backend"), []byte("attempt to connect to"),
		[]byte("error reading status line from remote server"), []byte("connection refused"), []byte("connection reset by peer"),
	}
	tooManyOpenFiles = []byte("too many open files")
)

// ParseErrorLine は、nginx・Apache のエラーログの1行から、重大度と、決まった問題かを読む。重大度の無い行（続きの行など）は false。
//
//	2026/12/07 10:00:00 [error] 1234#1234: *5 upstream timed out (110: Connection timed out) while reading response header from upstream, …
//	[Sun Dec 07 10:00:00.123456 2026] [proxy_fcgi:error] [pid 1234:tid 5678] (70007)The timeout specified has expired: [client 192.0.2.1:5678] AH01075: …
//	[Sun Dec 07 10:00:00 2026] [error] [client 192.0.2.1] …（Apache 2.2）
func ParseErrorLine(line []byte) (ErrorLine, bool) {
	var e ErrorLine
	rest := line
	// 先頭から3つまでの [ ] の中に、重大度（Apache 2.4 は「モジュール:重大度」）を探す
	for range 3 {
		i := bytes.IndexByte(rest, '[')
		if i < 0 || i > 64 {
			break
		}
		j := bytes.IndexByte(rest[i:], ']')
		if j < 0 {
			break
		}
		token := rest[i+1 : i+j]
		if k := bytes.LastIndexByte(token, ':'); k >= 0 {
			token = token[k+1:]
		}
		if level := string(bytes.ToLower(token)); errorLevels[level] {
			e.Level = level
			break
		}
		rest = rest[i+j+1:]
	}
	if e.Level == "" {
		return e, false
	}

	lower := bytes.ToLower(line)
	for _, s := range upstreamTimeouts {
		if bytes.Contains(lower, s) {
			e.UpstreamTimeout = true
		}
	}
	if !e.UpstreamTimeout {
		if bytes.Contains(lower, []byte("upstream")) {
			for _, s := range nginxUpstreamFailures {
				if bytes.Contains(lower, s) {
					e.UpstreamFailed = true
				}
			}
		}
		for _, s := range apacheUpstreamFailures {
			if bytes.Contains(lower, s) && bytes.Contains(lower, []byte("ah0")) {
				e.UpstreamFailed = true
			}
		}
	}
	e.TooManyOpenFiles = bytes.Contains(lower, tooManyOpenFiles)

	return e, true
}

// logReason は、ログを読めなかった理由（送る形）。
func logReason(err error, path string) string {
	switch {
	case errors.Is(err, errNotAllowed):
		return "not_allowed:" + path
	case errors.Is(err, errUnsupported):
		return "unsupported_format:" + path
	case errors.Is(err, fs.ErrNotExist):
		return "not_found:" + path
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied:" + path
	default:
		return "read_error:" + path
	}
}
