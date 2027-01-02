package apps

import (
	"path"
	"slices"
	"strings"
)

// apacheConfigs は、Apache の設定ファイルと、その ServerRoot（相対パスの基準）。
var apacheConfigs = []struct{ file, serverRoot string }{
	{"/etc/apache2/apache2.conf", "/etc/apache2"},
	{"/etc/httpd/conf/httpd.conf", "/etc/httpd"},
}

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
		if r.fsys.stopped() {
			break
		}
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
	r.files.open[p] = true
	defer delete(r.files.open, p)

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
			if p := r.logPathArg(args[0]); p != "" && len(r.logs) < maxConfigLogs {
				r.logs = append(r.logs, apacheLog{kind: LogKindAccess, path: p, format: args[1], vhost: r.vhost})
			}
		}
	case "transferlog":
		if len(args) >= 1 {
			if p := r.logPathArg(args[0]); p != "" && len(r.logs) < maxConfigLogs {
				r.logs = append(r.logs, apacheLog{kind: LogKindAccess, path: p, vhost: r.vhost})
			}
		}
	case "errorlog":
		if len(args) >= 1 {
			if p := r.logPathArg(args[0]); p != "" && len(r.logs) < maxConfigLogs {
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
		if name == "virtualhost" && !slices.Contains(r.sections, "virtualhost") {
			r.closeVhost()
		}
		return
	}
}

func (r *apacheReader) closeVhost() {
	if r.vhost != nil && r.vhost.root != "" && len(r.roots) < maxRoots {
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
