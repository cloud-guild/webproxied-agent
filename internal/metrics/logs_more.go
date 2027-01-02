package metrics

// PHP・php-fpm・MariaDB・システムのログの行を数える（ログ監視の第2段階）。ログの本文・IPアドレスは送らない。

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

// PHPErrorCounts は、PHP のエラーログの件数。
type PHPErrorCounts struct {
	Fatal   uint64 `json:"fatal"`
	Parse   uint64 `json:"parse"`
	Warning uint64 `json:"warning"`
}

// FPMErrorCounts は、php-fpm のエラーログの件数。
type FPMErrorCounts struct {
	MaxChildren uint64 `json:"max_children"`
	Error       uint64 `json:"error"`
	Warning     uint64 `json:"warning"`
}

// FPMSlowCounts は、php-fpm の slowlog の件数。
type FPMSlowCounts struct {
	SlowRequests uint64 `json:"slow_requests"`
}

// MariaDBErrorCounts は、MariaDB（MySQL）のエラーログの件数。
type MariaDBErrorCounts struct {
	Error              uint64 `json:"error"`
	TooManyConnections uint64 `json:"too_many_connections"`
	InnoDBCorruption   uint64 `json:"innodb_corruption"`
	CrashRecovery      uint64 `json:"crash_recovery"`
}

// MariaDBSlowCounts は、MariaDB（MySQL）のスロークエリログの件数。
type MariaDBSlowCounts struct {
	SlowQueries uint64 `json:"slow_queries"`
}

// SystemCounts は、システムのログ（syslog・messages・journald）の件数。
type SystemCounts struct {
	IOError    uint64 `json:"io_error"`
	FSError    uint64 `json:"fs_error"`
	OOM        uint64 `json:"oom"`
	Segfault   uint64 `json:"segfault"`
	UnitFailed uint64 `json:"unit_failed"`
}

// AuthCounts は、認証のログ（auth.log・secure・journald）の件数。
type AuthCounts struct {
	SSHFailed uint64 `json:"ssh_failed"`
	// SSHFailedMaxPerIP は、窓の中で、同じIPアドレスからの失敗の最大の件数（アドレスは送らない）。
	SSHFailedMaxPerIP uint64 `json:"ssh_failed_max_per_ip"`
	SudoFailed        uint64 `json:"sudo_failed"`
}

const (
	phpFatal = iota
	phpParse
	phpWarning
)

const (
	fpmMaxChildren = iota
	fpmError
	fpmWarning
)

const slowEntries = 0

const (
	mariaDBError = iota
	mariaDBTooManyConnections
	mariaDBInnoDBCorruption
	mariaDBCrashRecovery
)

const (
	systemIOError = iota
	systemFSError
	systemOOM
	systemSegfault
	systemUnitFailed
)

const (
	authSSHFailed = iota
	authSudoFailed
)

// countsJSON は、送る件数（ソフトウェアと種類ごとの形）。
func (l *logFile) countsJSON() any {
	c := l.counts
	switch {
	case l.kind == LogKindAccess:
		return AccessCounts{Total: c[accessTotal], Status4xx: c[access4xx], Status5xx: c[access5xx]}
	case l.software == "php":
		return PHPErrorCounts{Fatal: c[phpFatal], Parse: c[phpParse], Warning: c[phpWarning]}
	case l.software == "php-fpm" && l.kind == LogKindError:
		return FPMErrorCounts{MaxChildren: c[fpmMaxChildren], Error: c[fpmError], Warning: c[fpmWarning]}
	case l.software == "php-fpm" && l.kind == LogKindSlow:
		return FPMSlowCounts{SlowRequests: c[slowEntries]}
	case l.software == "mariadb" && l.kind == LogKindError:
		return MariaDBErrorCounts{Error: c[mariaDBError], TooManyConnections: c[mariaDBTooManyConnections],
			InnoDBCorruption: c[mariaDBInnoDBCorruption], CrashRecovery: c[mariaDBCrashRecovery]}
	case l.software == "mariadb" && l.kind == LogKindSlow:
		return MariaDBSlowCounts{SlowQueries: c[slowEntries]}
	case l.kind == LogKindSystem:
		return SystemCounts{IOError: c[systemIOError], FSError: c[systemFSError], OOM: c[systemOOM],
			Segfault: c[systemSegfault], UnitFailed: c[systemUnitFailed]}
	case l.kind == LogKindAuth:
		maxPerIP := uint64(0)
		for _, n := range l.perIP {
			maxPerIP = max(maxPerIP, n)
		}
		return AuthCounts{SSHFailed: c[authSSHFailed], SSHFailedMaxPerIP: maxPerIP, SudoFailed: c[authSudoFailed]}
	default:
		return ErrorCounts{Emerg: c[errEmerg], Alert: c[errAlert], Crit: c[errCrit], Error: c[errError], Warn: c[errWarn],
			UpstreamTimeout: c[errUpstreamTimeout], UpstreamFailed: c[errUpstreamFailed], TooManyOpenFiles: c[errTooManyOpenFiles]}
	}
}

// head は、行の先頭（見出しを探す範囲）。
func head(line []byte, n int) []byte {
	return line[:min(len(line), n)]
}

// countPHP は、PHP のエラーログ（[07-Dec-2026 10:00:00 UTC] PHP Fatal error:  …）の1行を数える。
func (l *logFile) countPHP(line []byte) {
	h := head(line, 160)
	switch {
	case bytes.Contains(h, []byte("PHP Fatal error")):
		l.counts[phpFatal]++
	case bytes.Contains(h, []byte("PHP Parse error")):
		l.counts[phpParse]++
	case bytes.Contains(h, []byte("PHP Warning")):
		l.counts[phpWarning]++
	}
}

// countFPM は、php-fpm のエラーログ（[07-Dec-2026 10:00:00] WARNING: [pool www] server reached pm.max_children setting …）の1行を数える。
func (l *logFile) countFPM(line []byte) {
	i := bytes.Index(head(line, 64), []byte("] "))
	if i < 0 || line[0] != '[' {
		return
	}
	rest := line[i+2:]
	switch {
	case bytes.HasPrefix(rest, []byte("ERROR:")), bytes.HasPrefix(rest, []byte("ALERT:")):
		l.counts[fpmError]++
	case bytes.HasPrefix(rest, []byte("WARNING:")):
		l.counts[fpmWarning]++
	default:
		return
	}
	if bytes.Contains(rest, []byte("max_children")) {
		l.counts[fpmMaxChildren]++
	}
}

// countFPMSlow は、php-fpm の slowlog の、1件の始まりの行（[07-Dec-2026 10:00:00]  [pool www] pid 1234）を数える。
func (l *logFile) countFPMSlow(line []byte) {
	if len(line) > 0 && line[0] == '[' && bytes.Contains(head(line, 128), []byte("[pool ")) && bytes.Contains(head(line, 160), []byte("] pid ")) {
		l.counts[slowEntries]++
	}
}

// countMariaDB は、MariaDB・MySQL のエラーログ（2026-12-07 10:00:00 0 [ERROR] …、MySQL 8 は 2026-12-07T10:00:00.1Z 0 [ERROR] [MY-…] …）の1行を数える。
func (l *logFile) countMariaDB(line []byte) {
	if bytes.Contains(head(line, 64), []byte("[ERROR]")) {
		l.counts[mariaDBError]++
	}
	lower := bytes.ToLower(line)
	if bytes.Contains(lower, []byte("too many connections")) {
		l.counts[mariaDBTooManyConnections]++
	}
	if bytes.Contains(lower, []byte("innodb")) && bytes.Contains(lower, []byte("corrupt")) {
		l.counts[mariaDBInnoDBCorruption]++
	}
	if bytes.Contains(lower, []byte("starting crash recovery")) {
		l.counts[mariaDBCrashRecovery]++
	}
}

// countMariaDBSlow は、スロークエリログの、1件ごとにある行（# User@Host: …）を数える。
func (l *logFile) countMariaDBSlow(line []byte) {
	if bytes.HasPrefix(line, []byte("# User@Host:")) {
		l.counts[slowEntries]++
	}
}

var (
	ioErrors = [][]byte{[]byte("I/O error")}
	fsErrors = [][]byte{
		[]byte("EXT4-fs error"), []byte("EXT3-fs error"), []byte("EXT2-fs error"), []byte("BTRFS error"), []byte("BTRFS critical"),
		[]byte("XFS: Corruption"), []byte("Corruption detected"), []byte("Remounting filesystem read-only"),
	}
)

// countSystem は、システムのログの1行を数える。
func (l *logFile) countSystem(line []byte) {
	if containsAny(line, ioErrors) {
		l.counts[systemIOError]++
	}
	if containsAny(line, fsErrors) || (bytes.Contains(line, []byte("XFS (")) && bytes.Contains(line, []byte("Shutting down filesystem"))) {
		l.counts[systemFSError]++
	}
	// Out of memory: Killed process …・Memory cgroup out of memory: Killed process …（1回の強制終了に1行）
	if bytes.Contains(bytes.ToLower(line), []byte("out of memory: kill")) {
		l.counts[systemOOM]++
	}
	if bytes.Contains(line, []byte(" segfault at ")) {
		l.counts[systemSegfault]++
	}
	// systemd: nginx.service: Failed with result 'exit-code'.
	if bytes.Contains(line, []byte(": Failed with result '")) {
		l.counts[systemUnitFailed]++
	}
}

func containsAny(line []byte, list [][]byte) bool {
	for _, s := range list {
		if bytes.Contains(line, s) {
			return true
		}
	}

	return false
}

// maxIPs は、窓の中で数える、IPアドレスの数の上限（超えた新しいアドレスは、失敗の件数にだけ入れる）。
const maxIPs = 10000

// countAuth は、認証のログの1行を数える。
// SSH の失敗は、パスワードの間違い（Failed password for …。存在しないユーザーは Invalid user で数え、重ねない）・存在しないユーザー（Invalid user …）・
// 鍵だけのサーバーへの認証の途中の切断（Connection closed by authenticating user …）。sudo の失敗は、パスワードの間違いと、sudoers に無いユーザー。
func (l *logFile) countAuth(line []byte) {
	if bytes.Contains(line, []byte("sshd")) {
		failed := false
		switch {
		case bytes.Contains(line, []byte("Failed password for ")) && !bytes.Contains(line, []byte("Failed password for invalid user ")):
			failed = true
		case bytes.Contains(line, []byte("Invalid user ")):
			failed = true
		case bytes.Contains(line, []byte("Connection closed by authenticating user ")):
			failed = true
		}
		if failed {
			times := repeated(line)
			l.counts[authSSHFailed] += times
			if ip, ok := lineIP(line); ok {
				if l.perIP == nil {
					l.perIP = map[string]uint64{}
				}
				if _, seen := l.perIP[ip]; seen || len(l.perIP) < maxIPs {
					l.perIP[ip] += times
				}
			}
		}
	}
	if bytes.Contains(line, []byte("sudo")) && (bytes.Contains(line, []byte("incorrect password attempt")) || bytes.Contains(line, []byte("NOT in sudoers"))) {
		l.counts[authSudoFailed]++
	}
}

const maxRepeated = 100000

var reRepeated = regexp.MustCompile(`^[^\[]*\[\d+\]:? message repeated (\d{1,9}) times: \[ ?`)

func repeated(line []byte) uint64 {
	m := reRepeated.FindSubmatch(line)
	if m == nil {
		return 1
	}
	n, err := strconv.ParseUint(string(m[1]), 10, 64)
	if err != nil {
		return 1
	}

	return min(max(n, 1), maxRepeated)
}

// lineIP は、行の中の " from " の後（無ければ、最初）の IPアドレスを返す。
func lineIP(line []byte) (string, bool) {
	s := string(line)
	if i := strings.Index(s, " from "); i >= 0 {
		s = s[i+6:]
	} else if i := strings.Index(s, "authenticating user "); i >= 0 {
		s = s[i+20:]
	}
	for _, f := range strings.Fields(s) {
		if a, err := netip.ParseAddr(strings.Trim(f, "[]")); err == nil {
			return a.Unmap().String(), true
		}
	}

	return "", false
}

// ---- journald ----

// journalDirs は、journald の記録の場所（永続・一時）。
var journalDirs = []string{"/var/log/journal", "/run/log/journal"}

// journalOptions は、journalctl の実行の上限（多すぎる出力は捨て、次から末尾から読み直す）。
var journalOptions = command.Options{Timeout: 20 * time.Second, Limit: 32 << 20}

// journalMatches は、種類ごとに読む記録（system: カーネルと systemd、auth: auth・authpriv）。
var journalMatches = map[string][]string{
	LogKindSystem: {"_TRANSPORT=kernel", "+", "_PID=1"},
	LogKindAuth:   {"SYSLOG_FACILITY=4", "SYSLOG_FACILITY=10"},
}

// journal は、journald を journalctl で読む（決まったコマンドだけを使う）。
type journal struct {
	root string
	run  command.Runner
}

// JournalReadable は、journald の記録を読めるか（root は、ファイルを読む場所。テストで差し替える）。
// 記録のファイルが1つも無ければ fs.ErrNotExist、あっても開けなければ fs.ErrPermission。
func JournalReadable(root string) error {
	found := false
	for _, dir := range journalDirs {
		files, _ := filepath.Glob(filepath.Join(root, dir, "*", "*.journal"))
		for _, f := range files {
			found = true
			if fh, err := os.Open(f); err == nil {
				fh.Close()
				return nil
			}
		}
		// 中のディレクトリに入れないとき（グループに入っていない）
		if dirs, err := filepath.Glob(filepath.Join(root, dir, "*")); err == nil {
			for _, d := range dirs {
				if info, err := os.Stat(d); err == nil && info.IsDir() {
					found = true
				}
			}
		}
	}
	if !found {
		return fs.ErrNotExist
	}

	return fs.ErrPermission
}

// start は、今の末尾から読み始める（指定する前の記録は数えない）。
func (j *journal) start(l *logFile) error {
	l.cursor, l.since = "", time.Now()
	if err := JournalReadable(j.root); err != nil {
		return err
	}
	out, err := j.journalctl(append([]string{"-n", "1", "-o", "cat"}, journalMatches[l.kind]...))
	if err != nil {
		return err
	}
	l.cursor = cursorOf(out)

	return nil
}

// read は、前回から後の記録を数える。
func (j *journal) read(l *logFile) error {
	if err := JournalReadable(j.root); err != nil {
		return err
	}
	args := []string{"-o", "short-iso"}
	if l.cursor != "" {
		args = append(args, "--after-cursor="+l.cursor)
	} else {
		args = append(args, "--since=@"+strconv.FormatInt(l.since.Unix(), 10))
	}
	now := time.Now()
	out, err := j.journalctl(append(args, journalMatches[l.kind]...))
	if errors.Is(err, context.DeadlineExceeded) {
		l.cursor, l.since = "", now
	}
	if err != nil {
		return err
	}

	cursor := cursorOf(out)
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(line) == 0 || bytes.HasPrefix(line, []byte("-- ")) || len(line) > maxLine {
			continue
		}
		l.countLine(line)
	}
	if cursor == "" {
		// 記録が無い・出力が多すぎて途中で切れた。次は、今から読む
		l.since = now
	}
	l.cursor = cursor

	return nil
}

func (j *journal) journalctl(args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), journalOptions.Timeout)
	defer cancel()

	return j.run(ctx, journalOptions, "journalctl", append([]string{"--no-pager", "-q", "--show-cursor"}, args...)...)
}

// cursorOf は、journalctl --show-cursor の最後の行（-- cursor: …）のカーソル。
func cursorOf(out []byte) string {
	out = bytes.TrimRight(out, "\n")
	i := bytes.LastIndexByte(out, '\n')
	last := out[i+1:]
	if c, ok := bytes.CutPrefix(last, []byte("-- cursor: ")); ok {
		return string(c)
	}

	return ""
}
