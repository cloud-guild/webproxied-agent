package apps

// Web サーバー（nginx・Apache）の設定ファイルから、公開ディレクトリとドメイン名と、ログの場所・形式を読む。
// 完全なパーサーではなく、候補を見つけるのに要るもの（server・VirtualHost・root・DocumentRoot・ドメイン名・include・ログ）だけを読む。
// 壊れた設定でも止まらないよう、読めないもの・形の違うものは飛ばす。

import (
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

const (
	nginxConfig = "/etc/nginx/nginx.conf"
	nginxPrefix = "/etc/nginx"
	// maxBlockDepth は、nginx の { } の入れ子の深さの上限。
	maxBlockDepth = 64
	// maxHostLength は、ドメイン名の長さの上限。
	maxHostLength = 253
)

// apacheConfigs は、Apache の設定ファイルと、その ServerRoot（相対パスの基準）。
var apacheConfigs = []struct{ file, serverRoot string }{
	{"/etc/apache2/apache2.conf", "/etc/apache2"},
	{"/etc/httpd/conf/httpd.conf", "/etc/httpd"},
}

// configFiles は、読む設定ファイルを数え、同じファイルを2回読まない（include の繰り返しで止まらないよう）。
type configFiles struct {
	s     *state
	seen  map[string]bool
	count int
}

func newConfigFiles(s *state) *configFiles {
	return &configFiles{s: s, seen: map[string]bool{}}
}

// read は、設定ファイル（サーバーの上のパス）を読む。読めない・大きすぎる・数の上限を超えたものは、読まない。
func (c *configFiles) read(p string) ([]byte, bool) {
	if c.s.stopped() || c.seen[p] || c.count >= maxConfigFiles {
		return nil, false
	}
	c.seen[p] = true
	c.count++

	f, err := os.OpenFile(c.s.sys(p), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigSize {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigSize+1))
	if err != nil || len(data) > maxConfigSize {
		return nil, false
	}

	return data, true
}

// expand は、include のパターン（相対パスは base から）を、ファイルのパス（名前の順）にする。
// dirs なら、ディレクトリを指したとき、その下のファイルをすべて読む（Apache）。
func (c *configFiles) expand(pattern, base string, dirs bool) []string {
	if pattern == "" || strings.Contains(pattern, "$") {
		return nil
	}
	if !strings.HasPrefix(pattern, "/") {
		pattern = base + "/" + pattern
	}
	pattern = path.Clean(pattern)

	var paths []string
	if strings.ContainsAny(pattern, "*?[") {
		matches, err := filepath.Glob(c.s.sys(pattern))
		if err != nil {
			return nil
		}
		for _, m := range matches {
			if rel, err := filepath.Rel(c.s.sys("/"), m); err == nil {
				paths = append(paths, "/"+filepath.ToSlash(rel))
			}
		}
		sort.Strings(paths)
	} else {
		paths = []string{pattern}
	}

	if !dirs {
		return paths
	}
	var files []string
	for _, p := range paths {
		files = append(files, c.filesUnder(p, 0)...)
	}

	return files
}

// filesUnder は、p がディレクトリなら、その下のファイルを（名前の順に、決まった深さまで）返す。ファイルなら p だけ。
func (c *configFiles) filesUnder(p string, depth int) []string {
	info, err := os.Stat(c.s.sys(p))
	if err != nil {
		return nil
	}
	if !info.IsDir() {
		return []string{p}
	}
	if depth >= maxIncludeDepth {
		return nil
	}
	entries, err := os.ReadDir(c.s.sys(p))
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		files = append(files, c.filesUnder(p+"/"+e.Name(), depth+1)...)
		if len(files) >= maxConfigFiles {
			break
		}
	}

	return files
}

// hostPattern は、ドメイン名として受け付ける形（英小文字・数字・ハイフン・ドット）。
var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// normalizeHost は、設定のドメイン名を、送る形にする（小文字・ポートを除く）。送らないもの（_・* を含む・正規表現・空）は空を返す。
func normalizeHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || strings.HasPrefix(s, "~") || strings.ContainsAny(s, "_*") {
		return ""
	}
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	s, _, _ = strings.Cut(s, "/")
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	// nginx の ".example.com" は、example.com とそのサブドメイン
	s = strings.TrimSuffix(strings.TrimPrefix(s, "."), ".")
	if len(s) > maxHostLength || !hostPattern.MatchString(s) || strings.Contains(s, "..") {
		return ""
	}

	return s
}

func addHosts(list []string, values ...string) []string {
	for _, v := range values {
		if h := normalizeHost(v); h != "" && !contains(list, h) && len(list) < MaxServerNames {
			list = append(list, h)
		}
	}

	return list
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}

	return false
}

// usableRoot は、公開ディレクトリとして使えるか（絶対パスで、変数を含まない）。
func usableRoot(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.Contains(p, "$")
}

// ---- nginx ----

type nginxToken struct {
	text string
	// punct は、; { } のどれか（語なら 0）。
	punct byte
}

// nginxTokens は、設定を語と区切り（; { }）に分ける。# から行の終わりまでは注釈。引用符で囲んだものは1つの語。
func nginxTokens(data []byte) []nginxToken {
	var toks []nginxToken
	s := string(data)
	for i := 0; i < len(s); {
		ch := s[i]
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			i++
		case ch == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case ch == ';' || ch == '{' || ch == '}':
			toks = append(toks, nginxToken{punct: ch})
			i++
		case ch == '"' || ch == '\'':
			var b strings.Builder
			i++
			for i < len(s) && s[i] != ch {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				b.WriteByte(s[i])
				i++
			}
			i++ // 閉じる引用符（無ければファイルの終わり）
			toks = append(toks, nginxToken{text: b.String()})
		default:
			start := i
			for i < len(s) {
				c := s[i]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '{' || c == '}' {
					// ${name} の { } は、語の一部
					if c == '{' && i > start && s[i-1] == '$' {
						if end := strings.IndexByte(s[i:], '}'); end >= 0 {
							i += end + 1
							continue
						}
					}
					break
				}
				if c == '\\' && i+1 < len(s) {
					i++
				}
				i++
			}
			toks = append(toks, nginxToken{text: s[start:i]})
		}
	}

	return toks
}

type nginxNode struct {
	name     string
	args     []string
	block    []nginxNode
	hasBlock bool
}

// parseNginx は、語と区切りを、ディレクティブの木にする。閉じていない { や、余分な } があっても止まらない。
func parseNginx(toks []nginxToken, pos *int, depth int) []nginxNode {
	var nodes []nginxNode
	var words []string
	for *pos < len(toks) {
		t := toks[*pos]
		*pos++
		switch t.punct {
		case 0:
			words = append(words, t.text)
		case ';':
			if len(words) > 0 {
				nodes = append(nodes, nginxNode{name: strings.ToLower(words[0]), args: words[1:]})
			}
			words = nil
		case '{':
			node := nginxNode{hasBlock: true}
			if len(words) > 0 {
				node.name, node.args = strings.ToLower(words[0]), words[1:]
			}
			if depth < maxBlockDepth {
				node.block = parseNginx(toks, pos, depth+1)
			} else {
				skipBlock(toks, pos)
			}
			nodes = append(nodes, node)
			words = nil
		case '}':
			// 一番外の余分な } は飛ばす
			if depth > 0 {
				return nodes
			}
			words = nil
		}
	}

	return nodes
}

// skipBlock は、深すぎる { } の中を読み飛ばす。
func skipBlock(toks []nginxToken, pos *int) {
	for level := 1; *pos < len(toks) && level > 0; *pos++ {
		switch toks[*pos].punct {
		case '{':
			level++
		case '}':
			level--
		}
	}
}

type nginxReader struct {
	fsys  *state
	files *configFiles
	roots []webRoot

	// formats は、log_format の名前と定義。logs は、見つけたログ（形式とドメイン名は、読み終えてから決める）。
	formats map[string]string
	logs    []nginxLog
}

// nginxLog は、access_log・error_log。
type nginxLog struct {
	kind, path, format string
	// srv は、書かれていた server { }（http の直下などなら nil）。
	srv *nginxServer
}

// nginxServer は、読んでいる server { } の値。
type nginxServer struct {
	names []string
	root  string
	// locationRoot は、location / の直下の root（server の直下に root が無いときだけ使う）。
	locationRoot string
}

func (r *nginxReader) read() []webRoot {
	r.files = newConfigFiles(r.fsys)
	r.formats = map[string]string{}
	r.file(nginxConfig, 0, nil)

	for _, l := range r.logs {
		ref := logRef{software: LogSoftwareNginx, kind: l.kind, path: r.fsys.logPath(l.path, nginxPrefix), config: true}
		if l.srv != nil {
			ref.names = l.srv.names
		}
		if l.kind == LogKindAccess {
			ref.format = formatLabel(l.format, r.formats[l.format])
		}
		r.fsys.addLog(ref)
	}

	return r.roots
}

// logDirective は、access_log・error_log・log_format を読む（ほかなら false）。
func (r *nginxReader) logDirective(n nginxNode, srv *nginxServer) bool {
	if n.hasBlock {
		return false
	}
	switch n.name {
	case "log_format":
		if len(n.args) >= 2 {
			def := n.args[1:]
			if strings.HasPrefix(def[0], "escape=") {
				def = def[1:]
			}
			if _, ok := r.formats[n.args[0]]; !ok {
				r.formats[n.args[0]] = strings.Join(def, "")
			}
		}
	case "access_log":
		// access_log path [format [buffer=… …]]（off・syslog:・変数を含むものは読まない）
		if len(n.args) >= 1 && usableLogPath(n.args[0]) {
			format := "combined"
			if len(n.args) >= 2 && !strings.Contains(n.args[1], "=") {
				format = n.args[1]
			}
			r.logs = append(r.logs, nginxLog{kind: LogKindAccess, path: n.args[0], format: format, srv: srv})
		}
	case "error_log":
		if len(n.args) >= 1 && usableLogPath(n.args[0]) {
			r.logs = append(r.logs, nginxLog{kind: LogKindError, path: n.args[0], srv: srv})
		}
	default:
		return false
	}

	return true
}

// logsIn は、server { } の中の location・if などの中のログを読む（ログだけ。入れ子も読む）。
func (r *nginxReader) logsIn(nodes []nginxNode, srv *nginxServer) {
	for _, n := range nodes {
		if n.hasBlock {
			r.logsIn(n.block, srv)
			continue
		}
		r.logDirective(n, srv)
	}
}

func (r *nginxReader) file(p string, depth int, srv *nginxServer) {
	data, ok := r.files.read(p)
	if !ok {
		return
	}
	toks := nginxTokens(data)
	pos := 0
	r.walk(parseNginx(toks, &pos, 0), depth, srv)
}

// walk は、ディレクティブを読む。srv が nil でなければ、server { } の中（その直下だけを読む）。
func (r *nginxReader) walk(nodes []nginxNode, depth int, srv *nginxServer) {
	for _, n := range nodes {
		if r.fsys.stopped() {
			return
		}
		if r.logDirective(n, srv) {
			continue
		}
		switch {
		case n.name == "include" && !n.hasBlock && len(n.args) > 0:
			if depth >= maxIncludeDepth {
				continue
			}
			for _, f := range r.files.expand(n.args[0], nginxPrefix, false) {
				r.file(f, depth+1, srv)
			}
		case srv == nil && n.name == "server" && n.hasBlock:
			s := &nginxServer{}
			r.walk(n.block, depth, s)
			root := s.root
			if root == "" {
				root = s.locationRoot
			}
			if root != "" {
				r.roots = append(r.roots, webRoot{dir: root, source: SourceNginx, names: s.names})
			}
		case srv == nil && n.hasBlock:
			r.walk(n.block, depth, nil)
		case srv != nil && n.hasBlock && n.name == "location" && len(n.args) == 1 && n.args[0] == "/":
			// よくある書き方: location / { root …; }（その直下だけ。ほかの location・if の中の root は読まない）
			for _, c := range n.block {
				if !c.hasBlock && c.name == "root" && len(c.args) == 1 && srv.locationRoot == "" && usableRoot(c.args[0]) {
					srv.locationRoot = c.args[0]
				}
			}
			r.logsIn(n.block, srv)
		case srv != nil && n.hasBlock:
			// ほかの location・if などの中の root は読まない（ログは読む）
			r.logsIn(n.block, srv)
		case srv != nil && n.name == "server_name":
			srv.names = addHosts(srv.names, n.args...)
		case srv != nil && n.name == "root" && len(n.args) == 1 && srv.root == "":
			if usableRoot(n.args[0]) {
				srv.root = n.args[0]
			}
		}
	}
}

// ---- Apache ----

type apacheReader struct {
	fsys  *state
	files *configFiles
	roots []webRoot

	serverRoot string
	// sections は、開いている <…> の名前（小文字）。
	sections []string
	vhost    *apacheVhost
	global   string

	// logDir は、${APACHE_LOG_DIR} の値（Debian・Ubuntu の envvars）。
	logDir string
	// formats は、LogFormat の名前と定義。logs は、見つけたログ（形式とドメイン名は、読み終えてから決める）。
	formats map[string]string
	logs    []apacheLog
}

// apacheLog は、CustomLog・TransferLog・ErrorLog。
type apacheLog struct {
	kind, path string
	// format は、CustomLog の形式（名前か定義）。TransferLog は空。
	format string
	vhost  *apacheVhost
}

type apacheVhost struct {
	names []string
	root  string
}

func (r *apacheReader) read() []webRoot {
	r.files = newConfigFiles(r.fsys)
	for _, conf := range apacheConfigs {
		r.serverRoot, r.sections, r.vhost, r.global = conf.serverRoot, nil, nil, ""
		r.formats, r.logs, r.logDir = map[string]string{}, nil, r.envLogDir(conf.serverRoot)
		r.file(conf.file, 0)
		r.closeVhost()
		if r.global != "" {
			r.roots = append(r.roots, webRoot{dir: r.global, source: SourceApache})
		}
		r.addLogs()
	}

	return r.roots
}

// envLogDir は、Debian・Ubuntu の envvars の APACHE_LOG_DIR（無ければ /var/log/apache2）。
func (r *apacheReader) envLogDir(serverRoot string) string {
	dir := "/var/log/apache2"
	data, ok := r.files.read(serverRoot + "/envvars")
	if !ok {
		return dir
	}
	for _, line := range strings.Split(string(data), "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "export APACHE_LOG_DIR=")
		if !ok {
			continue
		}
		v = strings.ReplaceAll(strings.Trim(v, `"'`), "$SUFFIX", "")
		if usableRoot(v) {
			dir = path.Clean(v)
		}
	}

	return dir
}

// addLogs は、見つけたログの形式とドメイン名を決めて、候補に加える。
func (r *apacheReader) addLogs() {
	for _, l := range r.logs {
		ref := logRef{software: LogSoftwareApache, kind: l.kind, path: r.fsys.logPath(l.path, r.serverRoot), config: true}
		if l.vhost != nil {
			ref.names = l.vhost.names
		}
		if l.kind == LogKindAccess && l.format != "" {
			if def, ok := r.formats[l.format]; ok {
				ref.format = formatLabel(l.format, def)
			} else if strings.Contains(l.format, "%") {
				ref.format = formatLabel("", l.format)
			} else {
				ref.format = formatLabel(l.format, "")
			}
		}
		r.fsys.addLog(ref)
	}
}

// logPathArg は、ログのパスの値（${APACHE_LOG_DIR} を置き換える）。使えないもの（パイプ・syslog・ほかの変数）は空。
func (r *apacheReader) logPathArg(p string) string {
	p = strings.ReplaceAll(p, "${APACHE_LOG_DIR}", r.logDir)
	if !usableLogPath(p) {
		return ""
	}

	return p
}

func (r *apacheReader) file(p string, depth int) {
	data, ok := r.files.read(p)
	if !ok {
		return
	}

	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		if r.fsys.stopped() {
			return
		}
		line := strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
		// 行の終わりの \ は、次の行に続く
		if strings.HasSuffix(line, "\\") {
			var joined strings.Builder
			for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
				i++
				joined.WriteString(strings.TrimSuffix(line, "\\"))
				joined.WriteByte(' ')
				line = strings.TrimSpace(strings.TrimRight(lines[i], "\r"))
			}
			joined.WriteString(line)
			line = joined.String()
		}
		if line == "" || line[0] == '#' {
			continue
		}
		r.line(line, depth)
	}
}

func (r *apacheReader) line(line string, depth int) {
	if strings.HasPrefix(line, "</") {
		name := strings.ToLower(strings.TrimSpace(strings.Trim(line[2:], "> \t")))
		r.closeSection(name)
		return
	}
	if strings.HasPrefix(line, "<") {
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line[1:]), ">"))
		words := splitWords(inner)
		if len(words) == 0 {
			return
		}
		name := strings.ToLower(words[0])
		r.sections = append(r.sections, name)
		if name == "virtualhost" && r.vhost == nil {
			r.vhost = &apacheVhost{}
		}
		return
	}

	words := splitWords(line)
	if len(words) == 0 {
		return
	}
	name, args := strings.ToLower(words[0]), words[1:]
	switch name {
	case "include", "includeoptional":
		if depth >= maxIncludeDepth || len(args) == 0 {
			return
		}
		for _, f := range r.files.expand(args[0], r.serverRoot, true) {
			r.file(f, depth+1)
		}
	case "serverroot":
		if len(args) == 1 && usableRoot(args[0]) {
			r.serverRoot = path.Clean(args[0])
		}
	case "documentroot":
		if len(args) != 1 || !usableRoot(args[0]) {
			return
		}
		if r.vhost != nil {
			r.vhost.root = args[0]
		} else if r.global == "" {
			r.global = args[0]
		}
	case "servername":
		if r.vhost != nil && len(args) > 0 {
			r.vhost.names = addHosts(r.vhost.names, args[0])
		}
	case "serveralias":
		if r.vhost != nil {
			r.vhost.names = addHosts(r.vhost.names, args...)
		}
	case "logformat":
		// LogFormat "定義" 名前（名前の無いものは TransferLog の形式。読まない）
		if len(args) >= 2 {
			r.formats[args[1]] = args[0]
		}
	case "customlog":
		if len(args) >= 2 {
			if p := r.logPathArg(args[0]); p != "" {
				r.logs = append(r.logs, apacheLog{kind: LogKindAccess, path: p, format: args[1], vhost: r.vhost})
			}
		}
	case "transferlog":
		if len(args) >= 1 {
			if p := r.logPathArg(args[0]); p != "" {
				r.logs = append(r.logs, apacheLog{kind: LogKindAccess, path: p, vhost: r.vhost})
			}
		}
	case "errorlog":
		if len(args) >= 1 {
			if p := r.logPathArg(args[0]); p != "" {
				r.logs = append(r.logs, apacheLog{kind: LogKindError, path: p, vhost: r.vhost})
			}
		}
	}
}

// closeSection は、</name> で、開いている同じ名前の <name> を閉じる（間に閉じ忘れがあれば、それも閉じる）。
func (r *apacheReader) closeSection(name string) {
	for i := len(r.sections) - 1; i >= 0; i-- {
		if r.sections[i] != name {
			continue
		}
		r.sections = r.sections[:i]
		if name == "virtualhost" && !contains(r.sections, "virtualhost") {
			r.closeVhost()
		}
		return
	}
}

func (r *apacheReader) closeVhost() {
	if r.vhost != nil && r.vhost.root != "" {
		r.roots = append(r.roots, webRoot{dir: r.vhost.root, source: SourceApache, names: r.vhost.names})
	}
	r.vhost = nil
}

// splitWords は、Apache の設定の1行を語に分ける（"…"・'…' で囲んだものは1つの語）。
func splitWords(line string) []string {
	var words []string
	for i := 0; i < len(line); {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			break
		}
		if q := line[i]; q == '"' || q == '\'' {
			var b strings.Builder
			i++
			for i < len(line) && line[i] != q {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				b.WriteByte(line[i])
				i++
			}
			i++
			words = append(words, b.String())
			continue
		}
		start := i
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		words = append(words, line[start:i])
	}

	return words
}
