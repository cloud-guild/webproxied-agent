package apps

// Web サーバー（nginx・Apache）の設定ファイルから、公開ディレクトリとドメイン名と、ログの場所・形式を読む。
// 完全なパーサーではなく、候補を見つけるのに要るもの（server・VirtualHost・root・DocumentRoot・ドメイン名・include・ログ）だけを読む。
// 壊れた設定でも止まらないよう、読めないもの・形の違うものは飛ばす。

import (
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/cloud-guild/webproxied-agent/internal/rootfs"
)

// maxHostLength は、ドメイン名の長さの上限。
const maxHostLength = 253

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
		paths, _ = rootfs.Glob(c.s.root, pattern)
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
		if h := normalizeHost(v); h != "" && !slices.Contains(list, h) && len(list) < MaxServerNames {
			list = append(list, h)
		}
	}

	return list
}

// usableRoot は、公開ディレクトリとして使えるか（絶対パスで、変数を含まない）。
func usableRoot(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.Contains(p, "$")
}
