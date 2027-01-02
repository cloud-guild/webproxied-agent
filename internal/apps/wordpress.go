package apps

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
)

const (
	// maxPlugins は、1つのアプリで読むプラグイン・テーマの数の上限。
	maxPlugins = 2000
	// maxPluginFiles は、プラグインの主ファイルを探すとき、1つのプラグインで読む .php の数の上限。
	maxPluginFiles = 50
	// headerSize は、プラグイン・テーマの見出し（Plugin Name: など）を探す、ファイルの先頭の大きさ（WordPressと同じ8KB）。
	headerSize = 8 << 10
)

var wpVersion = regexp.MustCompile(`\$wp_version\s*=\s*['"]([^'"]+)['"]`)

// ParseWPVersion は、wp-includes/version.php の $wp_version を読む。
func ParseWPVersion(data []byte) string {
	if m := wpVersion.FindSubmatch(data); m != nil {
		return string(m[1])
	}

	return ""
}

// wpHeaders は、読む見出し（WordPressの get_file_data と同じ形）。
var wpHeaders = map[string]*regexp.Regexp{
	"Plugin Name": wpHeader("Plugin Name"),
	"Version":     wpHeader("Version"),
}

func wpHeader(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?mi)^(?:[ \t]*<\?php)?[ \t/*#@]*` + regexp.QuoteMeta(name) + `:(.*)$`)
}

// ParseWPHeader は、プラグイン・テーマのファイルの見出し（"Version: 1.0" など）を、WordPressの get_file_data と同じ決まりで読む。
func ParseWPHeader(data []byte, name string) (string, bool) {
	re, ok := wpHeaders[name]
	if !ok {
		re = wpHeader(name)
	}
	m := re.FindSubmatch(bytes.ReplaceAll(data, []byte("\r"), []byte("\n")))
	if m == nil {
		return "", false
	}

	// コメントの終わり（*/）や ?> より後ろは除く
	v := string(m[1])
	if i := strings.Index(v, "*/"); i >= 0 {
		v = v[:i]
	}
	if i := strings.Index(v, "?>"); i >= 0 {
		v = v[:i]
	}

	return strings.TrimSpace(v), true
}

// WordPress の内容のディレクトリの状態
const (
	WPDirOK       = "ok"
	WPDirNotFound = "not_found"
	WPDirError    = "error"
)

// WordPress は、WordPress と判断したディレクトリで、プラグイン・mu-plugins・テーマのディレクトリを読めたか。
type WordPress struct {
	Plugins   WPDir `json:"plugins"`
	MuPlugins WPDir `json:"mu_plugins"`
	Themes    WPDir `json:"themes"`
}

// WPDir は、WordPress の内容の1つのディレクトリを読めたか。
type WPDir struct {
	// Dir は、アプリケーションのディレクトリからの相対パス。
	Dir string `json:"dir"`
	// Status は、ok（読めた。0件を含む）・not_found（ディレクトリが無い）・error（読めないものがあった）のどれか。
	Status string `json:"status"`
	// Error は、error のときだけ、読めなかった最初の理由（permission_denied:<パス> など。パスはアプリケーションのディレクトリからの相対パス）。
	Error string `json:"error,omitempty"`
	// Count は、版を読めたものの数（プラグインは主ファイルの見出し、テーマは style.css、mu-plugins は直下の .php を読めたもの）。
	Count int `json:"count"`
	// Unrecognized は、プラグインのディレクトリで、主ファイル（Plugin Name: を持つ .php）が見つからないサブディレクトリの数（消し残しなど）。
	Unrecognized int `json:"unrecognized,omitempty"`
}

// fail は、読めなかったことを記録する（最初の理由だけを残す）。無いファイルなど、理由にしないものは無視する。
func (w *WPDir) fail(err error, file string) {
	reason := fileReason(err, file)
	if errors.Is(err, errOutside) {
		reason = "outside:" + file
	}
	if reason == "" {
		return
	}
	if w.Status != WPDirError {
		w.Status, w.Error = WPDirError, reason
	}
}

// openWPDir は、内容のディレクトリを確かめる（無ければ not_found、読めなければ error）。
func (d appDir) openWPDir(rel string) (WPDir, bool) {
	w := WPDir{Dir: rel, Status: WPDirOK}
	inner, err := d.resolve(rel)
	if err == nil {
		var info os.FileInfo
		if info, err = d.r.Stat(inner); err == nil && !info.IsDir() {
			err = syscall.ENOTDIR
		}
	}
	switch {
	case err == nil:
		return w, true
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		w.Status = WPDirNotFound
	default:
		w.fail(err, rel)
		if w.Status != WPDirError {
			w.Status, w.Error = WPDirError, "read_error:"+rel
		}
	}

	return w, false
}

// wordpress は、WordPressの本体・プラグイン・mu-plugins・テーマの版を読む。読めなかったファイルは record に渡す。
// WordPress と判断した（本体の版を読めた、または wp-content がある）ときは、内容のディレクトリの状態も返す。
func (d appDir) wordpress(record func(error, string)) ([]Package, bool, *WordPress) {
	var list []Package

	if data, err := d.readHead("wp-includes/version.php", 64<<10); err == nil {
		if v := ParseWPVersion(data); v != "" {
			list = append(list, Package{Ecosystem: "wordpress-core", Name: "wordpress", Version: v, Direct: true})
		} else {
			record(errParse, "wp-includes/version.php")
		}
	} else {
		record(err, "wp-includes/version.php")
	}

	if len(list) == 0 && !d.exists("wp-content") {
		return nil, false, nil
	}

	wp := &WordPress{}
	fail := func(w *WPDir, err error, file string) {
		record(err, file)
		w.fail(err, file)
	}

	// プラグイン: サブディレクトリの主ファイルと、直下の1ファイルだけのプラグイン（hello.php など）
	var ok bool
	if wp.Plugins, ok = d.openWPDir("wp-content/plugins"); ok {
		plugins, err := d.subdirs(wp.Plugins.Dir, maxPlugins, func(err error, file string) { fail(&wp.Plugins, err, file) })
		if err != nil {
			fail(&wp.Plugins, err, wp.Plugins.Dir)
		}
		for _, slug := range plugins {
			v, state := d.pluginVersion(slug, func(err error, file string) { fail(&wp.Plugins, err, file) })
			switch state {
			case pluginFound:
				wp.Plugins.Count++
				list = append(list, Package{Ecosystem: "wordpress-plugin", Name: slug, Version: v, Direct: true})
			case pluginMissing:
				wp.Plugins.Unrecognized++
			}
		}
		for _, p := range d.headerFiles(&wp.Plugins, maxPlugins-len(plugins), fail) {
			wp.Plugins.Count++
			list = append(list, Package{Ecosystem: "wordpress-plugin", Name: p.Name, Version: p.Version, Direct: true})
		}
	}

	// mu-plugins: 直下の .php（WordPress は、サブディレクトリの中を読み込まない）
	if wp.MuPlugins, ok = d.openWPDir("wp-content/mu-plugins"); ok {
		for _, p := range d.headerFiles(&wp.MuPlugins, maxPlugins, fail) {
			if p.Name != "" {
				list = append(list, Package{Ecosystem: "wordpress-plugin", Name: p.Name, Version: p.Version, Direct: true, MustUse: true})
			}
		}
	}

	if wp.Themes, ok = d.openWPDir("wp-content/themes"); ok {
		themes, err := d.subdirs(wp.Themes.Dir, maxPlugins, func(err error, file string) { fail(&wp.Themes, err, file) })
		if err != nil {
			fail(&wp.Themes, err, wp.Themes.Dir)
		}
		for _, slug := range themes {
			file := path.Join(wp.Themes.Dir, slug, "style.css")
			data, err := d.readHead(file, headerSize)
			if err != nil {
				fail(&wp.Themes, err, file)
				continue
			}
			v, _ := ParseWPHeader(data, "Version")
			wp.Themes.Count++
			list = append(list, Package{Ecosystem: "wordpress-theme", Name: slug, Version: v, Direct: true})
		}
	}

	return list, len(list) > 0, wp
}

// headerFile は、直下の .php の見出し。
type headerFile struct {
	// Name は、Plugin Name: があるときだけ、ファイル名から .php を除いたもの。
	Name    string
	Version string
}

// headerFiles は、ディレクトリの直下の .php を読む。
// プラグインのディレクトリでは Plugin Name: を持つものだけを、mu-plugins では読めたものすべてを返す（数を数えるため）。
func (d appDir) headerFiles(w *WPDir, limit int, fail func(*WPDir, error, string)) []headerFile {
	if limit <= 0 {
		return nil
	}
	files, err := d.files(w.Dir, ".php", limit)
	if err != nil {
		fail(w, err, w.Dir)
		return nil
	}

	mu := w.Dir == "wp-content/mu-plugins"
	var out []headerFile
	for _, f := range files {
		file := path.Join(w.Dir, f)
		data, err := d.readHead(file, headerSize)
		if err != nil {
			fail(w, err, file)
			continue
		}
		h := headerFile{}
		if _, ok := ParseWPHeader(data, "Plugin Name"); ok {
			h.Name = strings.TrimSuffix(f, ".php")
			h.Version, _ = ParseWPHeader(data, "Version")
		} else if !mu {
			continue
		}
		if mu {
			w.Count++
		}
		out = append(out, h)
	}

	return out
}

// プラグインのディレクトリを読んだ結果
const (
	// pluginFound は、主ファイルを読めた。
	pluginFound = iota
	// pluginMissing は、すべての .php を読めたが、主ファイルが無かった。
	pluginMissing
	// pluginFailed は、読めないものがあり、主ファイルが分からなかった。
	pluginFailed
)

// pluginVersion は、プラグインの主ファイル（直下の .php のうち Plugin Name: を持つもの。<スラッグ>.php を先に見る）の Version: を読む。
func (d appDir) pluginVersion(slug string, record func(error, string)) (string, int) {
	dir := path.Join("wp-content/plugins", slug)
	failed := false

	// <スラッグ>.php は、.php の数が上限を超えていても見る
	main := path.Join(dir, slug+".php")
	if data, err := d.readHead(main, headerSize); err == nil {
		if _, ok := ParseWPHeader(data, "Plugin Name"); ok {
			v, _ := ParseWPHeader(data, "Version")
			return v, pluginFound
		}
	} else if fileReason(err, main) != "" || errors.Is(err, errOutside) {
		record(err, main)
		failed = true
	}

	files, err := d.files(dir, ".php", maxPluginFiles)
	if err != nil {
		record(err, dir)
		return "", pluginFailed
	}

	for _, f := range files {
		if f == slug+".php" {
			continue
		}
		file := path.Join(dir, f)
		data, err := d.readHead(file, headerSize)
		if err != nil {
			if fileReason(err, file) != "" || errors.Is(err, errOutside) {
				record(err, file)
				failed = true
			}
			continue
		}
		if _, ok := ParseWPHeader(data, "Plugin Name"); ok {
			v, _ := ParseWPHeader(data, "Version")
			return v, pluginFound
		}
	}

	if failed {
		return "", pluginFailed
	}

	return "", pluginMissing
}
