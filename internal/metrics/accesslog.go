package metrics

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// MaxAccessLogs は、読むログ（アクセスログ・エラーログ）の数の上限。
const MaxAccessLogs = 20

// AccessLogDir は、読んでよいアクセスログの場所（アプリの応答で、任意のファイルを読ませない）。
var AccessLogDir = "/var/log/"

// maxReadPerCollect は、1回の集計で1つのログから読む量の上限（超えた分は飛ばして、末尾から読み直す）。
const maxReadPerCollect = 128 << 20

const minUnparsed = 10

// maxLine は、1行の長さの上限（超えた行は数えない）。
const maxLine = 64 << 10

// AccessLogSpec は、アプリが指定したアクセスログ（応答の access_logs）。
type AccessLogSpec struct {
	Path   string `json:"path"`
	Format string `json:"format"`
}

// AccessLog は、前回の送信から後に追記された行の件数。
type AccessLog struct {
	// WindowStart は、数え始めた時刻（送信に失敗したら、次の送信で同じ時刻から合わせて送る。アプリで重なりを見分けられる）。
	WindowStart   time.Time `json:"window_start"`
	WindowSeconds int64     `json:"window_seconds"`
	Total         uint64    `json:"total"`
	Status5xx     uint64    `json:"status_5xx"`
	// Unreadable は、読めなかったログ（権限が無い・無い・場所が許されていない・形式に対応していない）。
	Unreadable []string `json:"unreadable,omitempty"`
}

// supportedFormats は、対応するログの形式（nginx・apacheの combined。状態のコードの位置は common も同じ）。
var supportedFormats = map[string]bool{"combined": true, "common": true, "nginx": true, "apache": true, "nginx_combined": true, "apache_combined": true}

// ValidAccessLogPath は、読んでよいアクセスログか（AccessLogDir の下の、正規化された絶対パス）。
func ValidAccessLogPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && strings.HasPrefix(path, AccessLogDir) && !strings.ContainsRune(path, 0)
}

// allowedTarget は、シンボリックリンクを辿った先が、許された場所の中か（/var/log 自身がリンクなら、その先も許す）。
func allowedTarget(resolved string) bool {
	if ValidAccessLogPath(resolved) {
		return true
	}

	dir, err := filepath.EvalSymlinks(strings.TrimSuffix(AccessLogDir, "/"))
	return err == nil && filepath.Clean(resolved) == resolved && strings.HasPrefix(resolved, dir+"/")
}

// maxMissing は、ログが消えたまま作り直されないとき、古いログを閉じるまでの集計の回数（消えたファイルの容量を解放する）。
const maxMissing = 3

// SetAccessLogs は、読むアクセスログを決める（古いアプリの応答の access_logs）。件数は metrics.access_log で送る。
func (c *Collector) SetAccessLogs(specs []AccessLogSpec) {
	logs := make([]LogSpec, 0, len(specs))
	for _, spec := range specs {
		logs = append(logs, LogSpec{Path: spec.Path, Kind: LogKindAccess, Format: spec.Format})
	}
	c.setLogs(logs, true)
}

// SetLogs は、読むログを決める（アプリの応答の logs）。件数は、ログごとに metrics.logs で送る。
func (c *Collector) SetLogs(specs []LogSpec) {
	c.setLogs(specs, false)
}

// setLogs は、読むログを決める。新しいログは、今の末尾から読む。legacy なら、アクセスログの件数を合わせて metrics.access_log で送る。
func (c *Collector) setLogs(specs []LogSpec, legacy bool) {
	if len(specs) == 0 {
		if c.logs != nil {
			c.logs.close()
		}
		c.logs = nil
		return
	}

	now := c.Now()
	if c.logs == nil {
		c.logs = &accessLogs{files: map[string]*logFile{}, windowStart: now}
	}
	c.logs.legacy = legacy
	c.logs.journal = &journal{root: c.Root, run: c.Run}

	wanted := map[string]bool{}
	for _, spec := range specs {
		if len(wanted) >= MaxAccessLogs {
			break
		}
		if !countable(spec.Software, spec.Kind) {
			// 知らないソフトウェア・種類は数えない
			continue
		}
		// 同じパスでも、種類ごとに数える（journald は、system と auth の両方がある）。ソフトウェアが変わったら、数え直す
		key := logKey(spec.Path, spec.Kind)
		if f, ok := c.logs.files[key]; ok && f.software != spec.Software {
			f.close()
			delete(c.logs.files, key)
		}
		wanted[key] = true
		if f, ok := c.logs.files[key]; ok {
			if f.format != spec.Format {
				f.format, f.unparsed = spec.Format, 0
				// 対応していない形式に変えたら、数えるのをやめる（戻したら、その時の末尾から読む）
				if !supportedFormats[f.format] {
					f.close()
					f.startAtEnd = true
				}
			}
			continue
		}

		f := &logFile{path: spec.Path, software: spec.Software, kind: spec.Kind, format: spec.Format, startAtEnd: true, windowStart: now}
		if f.path == JournalPath {
			f.err = c.logs.journal.start(f)
		} else {
			f.err = f.open()
		}
		c.logs.files[key] = f
	}

	for key, f := range c.logs.files {
		if !wanted[key] {
			f.close()
			delete(c.logs.files, key)
		}
	}
}

func logKey(path, kind string) string {
	return path + "\x00" + kind
}

// accessLogs は、ログの読み取りの状態と、送る前の件数。
type accessLogs struct {
	// files は、パスと種類ごとのログ（logKey）。
	files map[string]*logFile
	// journal は、journald を読む（path が journald のログ）。
	journal *journal
	// legacy は、古いアプリの指定（access_logs）か。件数を合わせて metrics.access_log で送る。
	legacy      bool
	windowStart time.Time
	// total・s5xx は、metrics.access_log で送る、アクセスログを合わせた件数。
	total, s5xx uint64
	// lastCollect は、集計した時刻（送信に成功したら、次の期間の始まりにする）
	lastCollect time.Time
	// exclude は、ログの集計から除く行の条件（Collector の条件を、読む前に移す）
	exclude *logExclude
}

// read は、すべてのログの、前回から後に追記された行を数える。
func (a *accessLogs) read(now time.Time) {
	remaining := totalTemplateBudget
	for _, f := range a.files {
		before := f.counts
		f.exclude = a.exclude
		budget := min(templateBudget, max(remaining, minTemplateBudget))
		f.templated, f.budget = 0, budget
		if f.path == JournalPath {
			f.err = a.journal.read(f)
		} else {
			f.err = f.read()
		}
		remaining -= budget - f.budget
		if f.kind == LogKindAccess {
			a.total += f.counts[accessTotal] - before[accessTotal]
			a.s5xx += f.counts[access5xx] - before[access5xx]
		}
	}
	a.lastCollect = now
}

// collect は、ログを読み、アクセスログを合わせた件数を返す（metrics.access_log）。
func (a *accessLogs) collect(now time.Time) *AccessLog {
	a.read(now)
	return a.accessLog(now)
}

func (a *accessLogs) accessLog(now time.Time) *AccessLog {
	out := &AccessLog{}
	for _, f := range a.files {
		if f.err != nil && f.kind == LogKindAccess {
			out.Unreadable = append(out.Unreadable, f.path)
		}
	}
	sort.Strings(out.Unreadable)

	out.WindowStart = a.windowStart.UTC()
	out.WindowSeconds = seconds(now.Sub(a.windowStart))
	out.Total, out.Status5xx = a.total, a.s5xx

	return out
}

// list は、ログごとの件数を返す（metrics.logs。パスの順）。
func (a *accessLogs) list(now time.Time) []Log {
	out := make([]Log, 0, len(a.files))
	for _, f := range a.files {
		l := Log{Path: f.path, Kind: f.kind, WindowStart: f.windowStart.UTC(), WindowSeconds: seconds(now.Sub(f.windowStart)), Readable: f.err == nil}
		if f.err != nil {
			reason := logReason(f.err, f.path)
			l.Error = &reason
		}
		l.Counts = f.countsJSON()
		if f.kind == LogKindAccess {
			l.TopRequests = f.requestsJSON()
			l.TopClients = f.clientsJSON()
			l.TopUserAgents = f.userAgentsJSON()
		} else {
			l.Patterns = f.patternsJSON()
		}
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Kind < out[j].Kind
	})
	limitClientDetails(out, maxClientDetailBytes)

	return out
}

func seconds(d time.Duration) int64 {
	return int64(d.Round(time.Second) / time.Second)
}

func (a *accessLogs) commit() {
	if a.lastCollect.IsZero() {
		return
	}
	a.windowStart = a.lastCollect
	a.total, a.s5xx = 0, 0
	for _, f := range a.files {
		f.windowStart, f.counts, f.perIP, f.patterns, f.requests = a.lastCollect, [numCounts]uint64{}, nil, nil, nil
		f.clients, f.userAgents = clientCounter{}, nil
	}
}

func (a *accessLogs) close() {
	for _, f := range a.files {
		f.close()
	}
}

// headSize は、中身を空にした入れ替え（copytruncate）を見分けるため、控えておくログの先頭の長さ。
const headSize = 256

// logFile は、1つのアクセスログ。ログの入れ替え（名前の変更）に備え、開いたままにして、入れ替わったら古い方を読み切ってから新しい方へ移る。
type logFile struct {
	path     string
	software string
	kind     string
	format   string
	// counts は、送る前の件数（access: total・4xx・5xx、error: 重大度とパターン）。windowStart は、数え始めた時刻
	counts      [numCounts]uint64
	windowStart time.Time
	// perIP は、窓の中の、IPアドレスごとの SSH のログインの失敗の件数（最大の件数だけを送る。アドレスは送らない）
	perIP map[string]uint64
	// patterns・requests は、窓の中の、型ごと（アクセスログ以外）・リクエストごと（アクセスログ）の件数
	patterns, requests counter
	// exclude は、集計から除く行の条件（アクセスログと、nginx・Apache のエラーログ）
	exclude *logExclude
	// templated・budget は、今回の集計で型にした行の数と、残りの時間
	templated int
	budget    time.Duration
	// cursor・since は、journald の、前回に読んだ最後の記録と、カーソルが無いときに読み始める時刻（path が journald のとき）
	cursor string
	since  time.Time
	// err は、前回の読み取りで読めなかった理由
	err     error
	f       *os.File
	offset  int64
	partial []byte
	// skipping は、次の改行までを読み飛ばす途中か（長すぎる行・飛ばした先の途中からの行）
	skipping bool
	quote    byte
	unparsed int
	parsed   bool
	// startAtEnd は、次に開いたとき、末尾から読むか。前からあったログは末尾から（それまでの行は数えない）、
	// 後から作られたログや、入れ替わった新しいログは、先頭から読む
	startAtEnd bool
	// missing は、ログが消えたまま、続けて集計した回数
	missing    int
	clients    clientCounter
	userAgents counter
	// head は、ログの先頭（copytruncate で中身が入れ替わったかを見分ける）
	head []byte
}

var (
	errNotAllowed  = errors.New("読めないログです")
	errUnsupported = errors.New("対応していない形式です")
)

// open は、ログを開く。
func (l *logFile) open() error {
	if !ValidAccessLogPath(l.path) {
		return errNotAllowed
	}
	if l.kind == LogKindAccess && !supportedFormats[l.format] {
		return errUnsupported
	}

	// シンボリックリンクの先も、許された場所の中に限る
	resolved, err := filepath.EvalSymlinks(l.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// まだ無いログ。後から作られたら、先頭から読む
			l.startAtEnd = false
		}
		return err
	}
	if !allowedTarget(resolved) {
		return errNotAllowed
	}

	// 名前付きパイプなどで止まらないよう、待たずに開く。調べた後にリンクへ差し替えられても辿らない
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !openedWithin(f) {
		f.Close()
		return errNotAllowed
	}

	l.f, l.offset, l.partial, l.skipping, l.missing, l.head, l.quote = f, 0, nil, false, 0, nil, 0
	if l.startAtEnd {
		l.offset = info.Size()
		if l.offset > 0 {
			l.quote = lostQuote
		}
	}
	// 開けた後に閉じて開き直すとき（読めなくなった・形式を戻した）は、末尾から読む
	l.startAtEnd = true

	return nil
}

// openedWithin は、開いたファイルが、許された場所の中にあるか（調べてから開くまでの間に、途中のディレクトリを差し替えられても確かめる）。
func openedWithin(f *os.File) bool {
	if runtime.GOOS != "linux" {
		return true
	}

	conn, err := f.SyscallConn()
	if err != nil {
		return false
	}

	ok := false
	conn.Control(func(fd uintptr) {
		target, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(fd)))
		ok = err == nil && allowedTarget(target)
	})

	return ok
}

func (l *logFile) close() {
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

// read は、前回から後に追記された行を数える（counts に足す）。
func (l *logFile) read() error {
	if l.f == nil {
		if err := l.open(); err != nil {
			return err
		}
	}

	// 今開いているファイルの続きを読む（入れ替わっていても、古い方の残りを先に読み切る）
	if err := l.drain(); err != nil {
		l.close()
		return err
	}

	current, statErr := os.Stat(l.path)
	opened, _ := l.f.Stat()
	switch {
	case statErr != nil && !errors.Is(statErr, fs.ErrNotExist):
		if info, ok := opened.Sys().(*syscall.Stat_t); ok && info.Nlink == 0 {
			l.close()
			l.startAtEnd = false
		}
		return statErr
	case statErr != nil:
		// 入れ替えの途中（新しいログがまだ無い）なら、古い方を開いたまま、次の集計で確かめる。
		// 消えたまま作り直されなければ、閉じる（消えたファイルの容量を解放する）
		l.missing++
		if l.missing >= maxMissing {
			l.close()
			l.startAtEnd = false
		}
	case !os.SameFile(current, opened):
		// 名前を変えて入れ替えた。新しいログを先頭から読む（今開けなくても、開けたときに先頭から読む）
		l.close()
		l.startAtEnd = false
		if err := l.open(); err != nil {
			return err
		}
		if err := l.drain(); err != nil {
			l.close()
			return err
		}
	default:
		l.missing = 0
	}
	if l.parsed {
		l.unparsed, l.parsed = 0, false
	}
	if l.kind == LogKindAccess && l.unparsed >= minUnparsed {
		return errUnsupported
	}

	return nil
}

// truncated は、中身を空にして入れ替えた（copytruncate）か。大きさが前回より小さいか、先頭が控えと違えば、入れ替えたとみなす。
func (l *logFile) truncated(size int64) bool {
	if size < l.offset {
		return true
	}
	if len(l.head) == 0 {
		return false
	}

	buf := make([]byte, len(l.head))
	n, _ := l.f.ReadAt(buf, 0)
	return n != len(buf) || !bytes.Equal(buf, l.head)
}

// rememberHead は、ログの先頭を控える。
func (l *logFile) rememberHead(size int64) {
	if len(l.head) >= headSize || size <= int64(len(l.head)) {
		return
	}

	buf := make([]byte, min(size, headSize))
	if n, _ := l.f.ReadAt(buf, 0); n == len(buf) {
		l.head = buf
	}
}

// drain は、offset から末尾まで読み、終わりまで書かれた行を数える（途中までの行は、次に回す）。
func (l *logFile) drain() error {
	info, err := l.f.Stat()
	if err != nil {
		return err
	}
	if l.truncated(info.Size()) {
		// 中身を空にして入れ替えた（copytruncate）。先頭から読み直す
		l.offset, l.partial, l.skipping, l.head, l.quote = 0, nil, false, nil, 0
	}
	defer l.rememberHead(info.Size())
	if info.Size()-l.offset > maxReadPerCollect {
		// 読み切れないほど多いときは、飛ばして末尾の方から読む（集計の時間を限る）。飛ばした先の最初の行は途中からなので、数えない
		l.offset, l.partial, l.skipping, l.quote = info.Size()-maxReadPerCollect, nil, true, lostQuote
	}

	r := io.NewSectionReader(l.f, l.offset, info.Size()-l.offset)
	buf := make([]byte, 256<<10)
	for {
		n, readErr := r.Read(buf)
		data := buf[:n]
		l.offset += int64(n)

		for len(data) > 0 {
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				if !l.skipping && len(l.partial)+len(data) <= maxLine {
					l.partial = append(l.partial, data...)
				} else {
					// 長すぎる行は、数えない（行の終わりまで読み飛ばす）
					l.partial, l.skipping, l.quote = nil, true, lostQuote
				}
				break
			}

			line := data[:i]
			data = data[i+1:]
			if l.skipping {
				l.skipping = false
				continue
			}
			if len(l.partial)+len(line) > maxLine {
				l.partial, l.quote = nil, lostQuote
				continue
			}
			if len(l.partial) > 0 {
				line = append(l.partial, line...)
				l.partial = nil
			}
			l.countLine(line)
		}

		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

// ParseStatus は、combined（common）形式の行から、状態のコードを読む。
//
//	127.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET / HTTP/1.1" 200 2326 "-" "curl/8.0"
func ParseStatus(line []byte) (int, bool) {
	i := bytes.Index(line, []byte(`] "`))
	if i < 0 {
		return 0, false
	}

	// リクエストの行の終わりの " を探す（\" はエスケープされた " ）
	j := i + 3
	for ; j < len(line); j++ {
		if line[j] == '\\' {
			j++
			continue
		}
		if line[j] == '"' {
			break
		}
	}

	rest := line[min(j+1, len(line)):]
	if len(rest) < 4 || rest[0] != ' ' || (len(rest) > 4 && rest[4] != ' ') {
		return 0, false
	}

	status := 0
	for _, ch := range rest[1:4] {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		status = status*10 + int(ch-'0')
	}

	return status, status >= 100
}
