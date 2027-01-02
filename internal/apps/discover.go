package apps

// アプリケーションのディレクトリの候補を探す（読み取りだけ）。
//
// Web サーバーの設定ファイル（nginx・Apache）から公開ディレクトリとドメイン名を読み、よくある場所のディレクトリも探して、
// 目印（WordPress・composer.lock・npm のロックファイル）のあるディレクトリを候補にする。
// 送るのはパス・種類・見つけた場所・ドメイン名・読めるかだけで、設定ファイル・ファイルの中身は送らない。
// root で実行するコマンド（nginx -T など）は使わず、専用ユーザーで読める設定だけを読む（読めない設定は飛ばす）。

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	// MaxCandidates は、送る候補の数の上限。
	MaxCandidates = 50
	// MaxServerNames は、1つの候補のドメイン名の数の上限。
	MaxServerNames = 20
	// discoverTimeout は、探す時間の全体の上限。
	discoverTimeout = 10 * time.Second
	// maxConfigFiles は、1つの Web サーバーで読む設定ファイルの数の上限。
	maxConfigFiles = 200
	maxConfigReads = 5000
	// maxIncludeDepth は、include を辿る深さの上限。
	maxIncludeDepth = 10
	// maxConfigSize は、1つの設定ファイルの大きさの上限。
	maxConfigSize  = 1 << 20
	maxConfigTotal = 32 << 20
	maxGlobNames   = 20000
	// maxRoots は、設定から読む公開ディレクトリの数の上限。
	maxRoots      = 500
	maxConfigLogs = 5000
	// maxScanDepth は、よくある場所の下を探す深さ。
	maxScanDepth = 3
	// maxScanDirs は、よくある場所の下で見るディレクトリの数の上限。
	maxScanDirs = 5000
	// maxHomes は、/home の下で見るユーザーの数の上限。
	maxHomes = 500
	// parentLevels は、公開ディレクトリの親を、いくつ上まで見るか（Laravel の public・Bedrock の web/wp）。
	parentLevels = 2
)

// 種類と見つけた場所（並びは固定）
const (
	KindWordPress = "wordpress"
	KindComposer  = "composer"
	KindNpm       = "npm"

	SourceNginx  = "nginx"
	SourceApache = "apache"
	SourceScan   = "scan"
)

var (
	kindOrder   = []string{KindWordPress, KindComposer, KindNpm}
	sourceOrder = []string{SourceNginx, SourceApache, SourceScan}
)

// scanBases は、よくある場所。* は、ユーザーのホームディレクトリ（/home の直下）。
var scanBases = []string{"/var/www", "/srv", "/usr/share/nginx/html", "/home/*/public_html", "/home/*/www"}

// scanSkip は、よくある場所の下で、中に入らないディレクトリ（大きいもの・アプリの中の部品・デプロイの古い版）。
var scanSkip = map[string]bool{
	"node_modules": true, "vendor": true, "bower_components": true,
	"wp-content": true, "wp-includes": true, "wp-admin": true,
	"cache": true, "storage": true, "tmp": true, "log": true, "logs": true,
	"releases": true, "shared": true, "backup": true, "backups": true,
}

// Candidate は、アプリケーションのディレクトリの候補。
type Candidate struct {
	// Path は、目印のあるディレクトリの絶対パス（シンボリックリンクは解決しない。末尾の / は付けない）。
	Path string `json:"path"`
	// Kinds は、見つけた目印の種類（wordpress・composer・npm の順）。
	Kinds []string `json:"kinds"`
	// Sources は、どこから見つけたか（nginx・apache・scan の順）。
	Sources []string `json:"sources"`
	// ServerNames は、Web サーバーの設定で、このディレクトリ（またはその公開ディレクトリ）に結び付いたドメイン名。
	ServerNames []string `json:"server_names"`
	// Readable は、専用ユーザーで目印のファイルを読めたか。
	Readable bool `json:"readable"`
	// Error は、読めなかったときだけ（permission_denied:<パス>・read_error:<パス>）。
	Error string `json:"error,omitempty"`
}

// Discoverer は、候補を探す。1つの goroutine から使う。
type Discoverer struct {
	// Root は、ファイルを読む場所（テストで差し替える）。送るパスには含めない。
	Root string
	// Timeout は、探す時間の全体の上限。
	Timeout time.Duration

	// running は、時間切れの後も終わっていない前回の探索（終わるまで、新しく始めない）。
	running chan struct{}
}

// NewDiscoverer は、実際のサーバーを探す Discoverer を作る。
func NewDiscoverer() *Discoverer {
	return &Discoverer{Root: "/", Timeout: discoverTimeout}
}

// webRoot は、Web サーバーの設定から見つけた公開ディレクトリ（server・VirtualHost の1つ）と、そのドメイン名。
type webRoot struct {
	dir    string
	source string
	names  []string
}

// hit は、目印を確かめたディレクトリ（同じパスは後でまとめる）。
type hit struct {
	path     string
	kinds    []string
	source   string
	names    []string
	readable bool
	err      string
	// config は、Web サーバーの設定から見つけたか。
	config bool
}

// state は、探している間に見つけたもの（時間切れのとき、そこまでのものを送る）。
type state struct {
	mu       sync.Mutex
	hits     []hit
	logs     []logRef
	stop     bool
	cache    map[string]*markers
	scans    int
	root     string
	deadline time.Time
}

func (s *state) stopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stop || time.Now().After(s.deadline)
}

func (s *state) add(h hit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stop {
		s.hits = append(s.hits, h)
	}
}

// Discover は、候補を探す。1件も無いとき・時間切れのときは、空の配列（または途中までの結果）を返す。
// 前回の探索がまだ終わっていない（応答の無いマウントなど）ときは、探さずに nil を返す
// （送り先は、配列でない値を「キーが無い」と同じに扱い、前の候補を残す）。
func (d *Discoverer) Discover(ctx context.Context) []Candidate {
	apps, _ := d.DiscoverAll(ctx)
	return apps
}

// DiscoverAll は、アプリケーションのディレクトリの候補と、ログの候補を探す（Web サーバーの設定は、1回だけ読む）。
// 前回の探索がまだ終わっていないときは、どちらも nil を返す。
func (d *Discoverer) DiscoverAll(ctx context.Context) ([]Candidate, []LogCandidate) {
	if d.running != nil {
		select {
		case <-d.running:
			d.running = nil
		default:
			return nil, nil
		}
	}

	timeout := d.Timeout
	if timeout <= 0 {
		timeout = discoverTimeout
	}
	root := d.Root
	if root == "" {
		root = "/"
	}

	s := &state{cache: map[string]*markers{}, root: root, deadline: time.Now().Add(timeout)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			// 壊れた設定などで止まらないよう、ここまでに見つけたものを使う
			_ = recover()
		}()
		s.run(ctx)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		d.running = done
	case <-ctx.Done():
		d.running = done
	}

	s.mu.Lock()
	s.stop = true
	hits := slices.Clone(s.hits)
	logs := slices.Clone(s.logs)
	s.mu.Unlock()

	return merge(hits), s.mergeLogs(logs)
}

func (s *state) run(ctx context.Context) {
	var roots []webRoot
	roots = append(roots, (&nginxReader{fsys: s}).read()...)
	if !s.stopped() && ctx.Err() == nil {
		roots = append(roots, (&apacheReader{fsys: s}).read()...)
	}
	if len(roots) > maxRoots {
		roots = roots[:maxRoots]
	}
	if !s.stopped() && ctx.Err() == nil {
		s.scanLogs()
	}
	if !s.stopped() && ctx.Err() == nil {
		s.moreLogs()
	}

	for _, r := range roots {
		if s.stopped() || ctx.Err() != nil {
			return
		}
		s.checkRoot(r)
	}

	for _, base := range scanBases {
		if s.stopped() || ctx.Err() != nil {
			return
		}
		for _, dir := range s.expandBase(base) {
			s.scan(ctx, dir, 0)
		}
	}
}

// sys は、送るパス（サーバーの上のパス）を、読む場所のパスにする。
func (s *state) sys(p string) string {
	return filepath.Join(s.root, filepath.FromSlash(p))
}

// checkRoot は、公開ディレクトリと、その親の2つ上までを見る。目印のあるディレクトリを、それぞれ候補にする。
func (s *state) checkRoot(r webRoot) {
	dir := path.Clean(r.dir)
	if !validCandidatePath(dir) {
		return
	}

	// 公開ディレクトリに入れなければ、目印は分からないが、読めない候補として送る（読み取りの権限を与えれば、加えられるため）。
	// 親は、入れるものだけを続けて見る
	if denied := s.deniedDir(dir); denied != "" {
		s.add(hit{path: dir, kinds: []string{}, source: r.source, names: r.names, err: "permission_denied:" + denied, config: true})
	}

	for i, p := 0, dir; i <= parentLevels && validCandidatePath(p); i, p = i+1, path.Dir(p) {
		if s.stopped() {
			return
		}
		m := s.markers(p)
		if len(m.kinds) == 0 {
			continue
		}
		s.add(hit{path: p, kinds: m.kinds, source: r.source, names: r.names, readable: m.err == "", err: m.err, config: true})
	}
}

// deniedDir は、dir に入れないとき、入れない最初のディレクトリ（サーバーの上のパス）を返す。無いディレクトリ・入れるときは空。
func (s *state) deniedDir(dir string) string {
	info, err := os.Stat(s.sys(dir))
	if err == nil {
		if info.IsDir() && syscall.Access(s.sys(dir), 1) != nil {
			return dir
		}
		return ""
	}
	if !errors.Is(err, fs.ErrPermission) {
		return ""
	}

	// どの段で入れないかを、上から順に確かめる
	parts := strings.Split(strings.TrimPrefix(dir, "/"), "/")
	current := ""
	for _, part := range parts {
		current += "/" + part
		if syscall.Access(s.sys(current), 1) != nil {
			return current
		}
	}

	return dir
}

// expandBase は、よくある場所のパターン（/home/* の部分）を、ディレクトリのパスにする。
func (s *state) expandBase(base string) []string {
	before, after, ok := strings.Cut(base, "/*/")
	if !ok {
		return []string{base}
	}

	entries, err := readDirLimit(s.sys(before), maxHomes)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, name := range entries {
		dirs = append(dirs, before+"/"+name+"/"+after)
	}

	return dirs
}

// scan は、よくある場所の下を、深さ3まで探す。
func (s *state) scan(ctx context.Context, dir string, depth int) {
	if s.stopped() || ctx.Err() != nil || !validCandidatePath(dir) {
		return
	}
	s.mu.Lock()
	if s.scans >= maxScanDirs {
		s.mu.Unlock()
		return
	}
	s.scans++
	s.mu.Unlock()

	info, err := os.Stat(s.sys(dir))
	if err != nil || !info.IsDir() {
		return
	}

	if m := s.markers(dir); len(m.kinds) > 0 {
		s.add(hit{path: dir, kinds: m.kinds, source: SourceScan, names: nil, readable: m.err == "", err: m.err})
	}
	if depth >= maxScanDepth {
		return
	}

	names, err := readDirLimit(s.sys(dir), maxScanDirs)
	if err != nil {
		return
	}
	for _, name := range names {
		if scanSkip[name] {
			continue
		}
		s.scan(ctx, dir+"/"+name, depth+1)
	}
}

// readDirLimit は、ディレクトリの中のディレクトリ（ディレクトリを指すリンクを含む）の名前を、名前の順に返す（隠しディレクトリは除く）。
func readDirLimit(dir string, limit int) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var names []string
	for len(names) < limit {
		entries, err := f.ReadDir(256)
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || !utf8.ValidString(name) || len(names) >= limit {
				continue
			}
			if e.IsDir() {
				names = append(names, name)
				continue
			}
			if e.Type()&fs.ModeSymlink != 0 {
				if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.IsDir() {
					names = append(names, name)
				}
			}
		}
		if len(entries) == 0 || err != nil {
			break
		}
	}
	sort.Strings(names)

	return names, nil
}

// markers は、ディレクトリにある目印と、読めるか。
type markers struct {
	kinds []string
	err   string
}

func (s *state) markers(dir string) *markers {
	s.mu.Lock()
	if m, ok := s.cache[dir]; ok {
		s.mu.Unlock()
		return m
	}
	s.mu.Unlock()

	m := &markers{kinds: []string{}}
	var files []string
	isFile := func(name string) bool {
		info, err := os.Stat(s.sys(dir + "/" + name))
		return err == nil && info.Mode().IsRegular()
	}
	isDir := func(name string) bool {
		info, err := os.Stat(s.sys(dir + "/" + name))
		return err == nil && info.IsDir()
	}

	// WordPress: 本体（wp-includes）があり、wp-config.php か wp-content もあるディレクトリだけ。
	// 読めるかは、読むファイル（本体の版の wp-includes/version.php）で確かめる。
	// wp-config.php は秘密を含み、読めないのが正しい設定のため、読めるかを問わない。
	// wp-config.php だけのディレクトリ（本体の1つ上に wp-config.php を置く構成・Bedrock の web）は、WordPress としない
	if isDir("wp-includes") && (isFile("wp-config.php") || isDir("wp-content")) {
		m.kinds = append(m.kinds, KindWordPress)
		files = append(files, "wp-includes/version.php")
	}
	if isFile("composer.lock") {
		m.kinds = append(m.kinds, KindComposer)
		files = append(files, "composer.lock")
	}
	npm := false
	for _, lock := range []string{"package-lock.json", "yarn.lock", "pnpm-lock.yaml"} {
		if isFile(lock) {
			npm = true
			files = append(files, lock)
		}
	}
	if npm {
		m.kinds = append(m.kinds, KindNpm)
	}

	for _, file := range files {
		if reason := s.readReason(dir + "/" + file); reason != "" {
			m.err = reason
			break
		}
	}

	s.mu.Lock()
	s.cache[dir] = m
	s.mu.Unlock()

	return m
}

// readReason は、ファイルを読めなければ理由（permission_denied:<パス>・read_error:<パス>）を返す。中身は読まない。
func (s *state) readReason(p string) string {
	f, err := os.OpenFile(s.sys(p), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "permission_denied:" + p
		}
		return "read_error:" + p
	}
	f.Close()

	return ""
}

// validCandidatePath は、候補にできるパスか（絶対パス・/ そのものでない・アプリが受け付ける形）。
func validCandidatePath(p string) bool {
	return p != "/" && ValidDirectory(p)
}

// merge は、同じパスを1件にまとめ、並べ、上限までにする。
func merge(hits []hit) []Candidate {
	byPath := map[string]*Candidate{}
	config := map[string]bool{}
	var order []string
	for _, h := range hits {
		c, ok := byPath[h.path]
		if !ok {
			c = &Candidate{Path: h.path, Kinds: []string{}, Sources: []string{}, ServerNames: []string{}, Readable: h.readable, Error: h.err}
			byPath[h.path] = c
			order = append(order, h.path)
		}
		c.Kinds = union(c.Kinds, h.kinds, kindOrder)
		c.Sources = union(c.Sources, []string{h.source}, sourceOrder)
		for _, name := range h.names {
			if len(c.ServerNames) < MaxServerNames && !slices.Contains(c.ServerNames, name) {
				c.ServerNames = append(c.ServerNames, name)
			}
		}
		config[h.path] = config[h.path] || h.config
	}

	sort.SliceStable(order, func(i, j int) bool {
		if config[order[i]] != config[order[j]] {
			return config[order[i]]
		}
		return order[i] < order[j]
	})
	if len(order) > MaxCandidates {
		order = order[:MaxCandidates]
	}

	out := make([]Candidate, 0, len(order))
	for _, p := range order {
		c := byPath[p]
		if c.Readable {
			c.Error = ""
		}
		out = append(out, *c)
	}

	return out
}

// union は、a と b を合わせ、order の並びにする（order に無い値は除く）。
func union(a, b, order []string) []string {
	out := []string{}
	for _, v := range order {
		if slices.Contains(a, v) || slices.Contains(b, v) {
			out = append(out, v)
		}
	}

	return out
}
