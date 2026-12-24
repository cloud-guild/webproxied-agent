package apps

// ログの候補を探す（読み取りだけ）。
//
// Web サーバーの設定ファイル（nginx の access_log・error_log・log_format、Apache の CustomLog・TransferLog・ErrorLog・LogFormat）と、
// よくある場所（/var/log/nginx・/var/log/apache2・/var/log/httpd）から、ログの場所・種類・形式・読めるかを探す。
// ログの中身は読まない（開けるかだけを確かめる）。

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/cloud-guild/webproxied-agent/internal/metrics"
)

const (
	// MaxLogCandidates は、送るログの候補の数の上限。
	MaxLogCandidates = 50
	// maxLogScanFiles は、よくある場所の1つのディレクトリで見るファイルの数の上限。
	maxLogScanFiles = 1000
	// logDir は、エージェントが読むログの場所（ここの外のログは、候補にするが読めないものとする）。
	logDir = "/var/log/"
)

// ログのソフトウェアと種類
const (
	LogSoftwareNginx  = "nginx"
	LogSoftwareApache = "apache"
	LogKindAccess     = "access"
	LogKindError      = "error"
)

// logScanDirs は、よくある場所と、そのソフトウェア。
var logScanDirs = []struct{ dir, software string }{
	{"/var/log/nginx", LogSoftwareNginx},
	{"/var/log/apache2", LogSoftwareApache},
	{"/var/log/httpd", LogSoftwareApache},
}

// LogCandidate は、ログの候補。
type LogCandidate struct {
	// Software は、nginx・apache・php・php-fpm・mariadb・system のどれか。
	Software string `json:"software"`
	// Kind は、access・error・slow・system・auth のどれか。
	Kind string `json:"kind"`
	// Path は、ログの絶対パス（設定の中のリンクのディレクトリは、/var/log の下の実体のパスにする）。journald から読むものは journald。
	Path string `json:"path"`
	// Format は、アクセスログの形式（combined・common）。エラーログ・分からない形式・数えられない独自の形式は null。
	Format *string `json:"format"`
	// Readable は、専用ユーザーで開けたか。
	Readable bool `json:"readable"`
	// Error は、開けなかったときだけ（permission_denied:<パス>・not_found:<パス>・not_allowed:<パス>・read_error:<パス>）。
	Error *string `json:"error"`
	// ServerNames は、設定で、このログに結び付いたドメイン名（server・VirtualHost の中に書かれたもの）。
	ServerNames []string `json:"server_names"`
}

// logRef は、設定・よくある場所から見つけたログ（同じパスは後でまとめる）。
type logRef struct {
	software, kind, path string
	format               *string
	names                []string
	config               bool
}

func (s *state) addLog(r logRef) {
	if r.path != journalPath && !ValidDirectory(r.path) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stop {
		s.logs = append(s.logs, r)
	}
}

// formatLabel は、アクセスログの形式の名前・定義から、送る形式（数えられるものだけ）を決める。
func formatLabel(name, def string) *string {
	label := ""
	switch {
	case name == "combined" || name == "common":
		// 定義が組み込みと違っても、状態のコードの位置が同じなら数えられる
		if def == "" || countableFormat(def) {
			label = name
		}
	case def != "" && countableFormat(def):
		label = "combined"
	}
	if label == "" {
		return nil
	}

	return &label
}

// countableFormat は、状態のコードを数えられる形式か（時刻・"リクエスト"・状態のコードの順。combined・common と同じ位置）。
func countableFormat(def string) bool {
	def = strings.Join(strings.Fields(def), " ")
	for _, s := range []string{
		`[$time_local] "$request" $status`, // nginx
		`%t "%r" %>s`, `%t "%r" %s`,        // Apache
	} {
		if strings.Contains(def, s) {
			return true
		}
	}

	return false
}

// usableLogPath は、ログのパスとして使えるか（変数・パイプ・syslog などでない）。
func usableLogPath(p string) bool {
	return p != "" && !strings.ContainsAny(p, "$|") && !strings.Contains(p, ":") && p != "off" && p != "stderr" && p != "/dev/null"
}

// logPath は、設定のログのパス（相対パスは base から）を、送るパスにする。/var/log の外で、ディレクトリが /var/log の下へのリンクなら、その実体のパスにする。
func (s *state) logPath(p, base string) string {
	if !strings.HasPrefix(p, "/") {
		p = base + "/" + p
	}
	p = path.Clean(p)
	if strings.HasPrefix(p, logDir) {
		return p
	}

	// /etc/httpd/logs → /var/log/httpd など
	dir, err := filepath.EvalSymlinks(s.sys(path.Dir(p)))
	if err != nil {
		return p
	}
	rel, err := filepath.Rel(s.sys("/"), dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return p
	}
	if real := path.Join("/", filepath.ToSlash(rel), path.Base(p)); strings.HasPrefix(real, logDir) {
		return real
	}

	return p
}

// scanLogs は、よくある場所のログ（名前が .log・_log で終わり、access・error を含むもの。入れ替えた古いものは除く）を探す。
func (s *state) scanLogs() {
	for _, d := range logScanDirs {
		if s.stopped() {
			return
		}
		entries, err := os.ReadDir(s.sys(d.dir))
		if err != nil {
			continue
		}
		for i, e := range entries {
			if i >= maxLogScanFiles {
				break
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.IsDir() || !(strings.HasSuffix(name, ".log") || strings.HasSuffix(name, "_log")) {
				continue
			}
			kind := ""
			switch {
			case strings.Contains(name, "error"):
				kind = LogKindError
			case strings.Contains(name, "access"):
				kind = LogKindAccess
			default:
				continue
			}
			s.addLog(logRef{software: d.software, kind: kind, path: d.dir + "/" + name})
		}
	}
}

// logReason は、ログを開けなければ理由を返す（中身は読まない）。/var/log の外のログは not_allowed（エージェントは読まない）。
func (s *state) logReason(p string) string {
	if p == journalPath {
		switch err := metrics.JournalReadable(s.root); {
		case err == nil:
			return ""
		case errors.Is(err, fs.ErrNotExist):
			return "not_found:" + p
		default:
			return "permission_denied:" + p
		}
	}
	if !strings.HasPrefix(p, logDir) {
		return "not_allowed:" + p
	}

	f, err := os.OpenFile(s.sys(p), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return "not_found:" + p
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied:" + p
	default:
		return "read_error:" + p
	}
	defer f.Close()

	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "read_error:" + p
	}

	return ""
}

// mergeLogs は、同じパスを1件にまとめ（形式は設定で分かったもの、ドメイン名は合わせる）、読めるかを確かめ、並べ、上限までにする。
// 設定から見つけたものを先に、それぞれパスの順に並べる。
func (s *state) mergeLogs(refs []logRef) []LogCandidate {
	// 同じパスは1件にまとめる（journald だけは、system と auth を別にする）
	key := func(r logRef) string {
		if r.path == journalPath {
			return r.path + "\x00" + r.kind
		}
		return r.path
	}
	byPath := map[string]*LogCandidate{}
	config := map[string]bool{}
	var order []string
	for _, r := range refs {
		k := key(r)
		c, ok := byPath[k]
		if !ok {
			c = &LogCandidate{Software: r.software, Kind: r.kind, Path: r.path, ServerNames: []string{}}
			byPath[k] = c
			order = append(order, k)
		}
		if c.Format == nil && c.Kind == LogKindAccess && r.kind == LogKindAccess {
			c.Format = r.format
		}
		c.ServerNames = addHosts(c.ServerNames, r.names...)
		config[k] = config[k] || r.config
	}

	sort.SliceStable(order, func(i, j int) bool {
		if config[order[i]] != config[order[j]] {
			return config[order[i]]
		}
		return order[i] < order[j]
	})
	if len(order) > MaxLogCandidates {
		order = order[:MaxLogCandidates]
	}

	out := make([]LogCandidate, 0, len(order))
	for _, k := range order {
		c := byPath[k]
		if reason := s.logReason(c.Path); reason != "" {
			c.Error = &reason
		} else {
			c.Readable = true
		}
		out = append(out, *c)
	}

	return out
}
