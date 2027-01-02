package apps

import "strings"

const (
	nginxConfig = "/etc/nginx/nginx.conf"
	nginxPrefix = "/etc/nginx"
	// maxBlockDepth は、nginx の { } の入れ子の深さの上限。
	maxBlockDepth = 64
)

type nginxToken struct {
	text string
	// punct は、; { } のどれか（語なら 0）。
	punct byte
}

// nginxTokens は、設定を語と区切り（; { }）に分ける。# から行の終わりまでは注釈。引用符で囲んだものは1つの語。
func nginxTokens(data []byte) []nginxToken {
	var toks []nginxToken
	s := string(data)
	closable := true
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
					if c == '{' && i > start && s[i-1] == '$' && closable {
						end := strings.IndexByte(s[i:], '}')
						if end >= 0 {
							i += end + 1
							continue
						}
						closable = false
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
		if r.fsys.stopped() {
			break
		}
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
		if len(n.args) >= 1 && usableLogPath(n.args[0]) && len(r.logs) < maxConfigLogs {
			format := "combined"
			if len(n.args) >= 2 && !strings.Contains(n.args[1], "=") {
				format = n.args[1]
			}
			r.logs = append(r.logs, nginxLog{kind: LogKindAccess, path: n.args[0], format: format, srv: srv})
		}
	case "error_log":
		if len(n.args) >= 1 && usableLogPath(n.args[0]) && len(r.logs) < maxConfigLogs {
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
	r.files.open[p] = true
	defer delete(r.files.open, p)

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
			if root != "" && len(r.roots) < maxRoots {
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
