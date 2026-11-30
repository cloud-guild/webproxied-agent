package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func discover(t *testing.T, root string) []Candidate {
	t.Helper()
	got := (&Discoverer{Root: root, Timeout: 10 * time.Second}).Discover(context.Background())
	if got == nil {
		t.Fatal("nil を返した（空の配列にする）")
	}

	return got
}

func testdataRoot(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("testdata", "discover", name))
	if err != nil {
		t.Fatal(err)
	}

	return root
}

// Ubuntu: nginx の sites-enabled（リンク）、Apache の sites-enabled、Laravel の public、Bedrock、/home/*/public_html
func TestDiscoverUbuntu(t *testing.T) {
	got := discover(t, testdataRoot(t, "ubuntu"))
	want := []Candidate{
		// Bedrock: 親の composer.lock の候補だけ（公開ディレクトリ web は wp-config.php だけのため、WordPress の候補にしない）
		{Path: "/srv/blog", Kinds: []string{"composer"}, Sources: []string{"apache", "scan"}, ServerNames: []string{"blog.example.com", "www.blog.example.com"}, Readable: true},
		// Laravel: 公開ディレクトリ（public）の1つ上
		{Path: "/var/www/shop/current", Kinds: []string{"composer", "npm"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"shop.example.com", "www.shop.example.com"}, Readable: true},
		// よくある場所だけで見つけたもの（設定で見つけたものの後）
		{Path: "/home/alice/public_html", Kinds: []string{"wordpress"}, Sources: []string{"scan"}, ServerNames: []string{}, Readable: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候補が違う:\n got: %+v\nwant: %+v", got, want)
	}
}

// AlmaLinux: httpd の conf.d・グローバルの DocumentRoot、nginx の conf.d。同じパスは1件にまとめる
func TestDiscoverAlmaLinux(t *testing.T) {
	got := discover(t, testdataRoot(t, "almalinux"))
	want := []Candidate{
		{Path: "/var/www/app", Kinds: []string{"composer", "npm"}, Sources: []string{"nginx", "apache", "scan"}, ServerNames: []string{"api.example.jp", "static.example.jp", "app.example.jp"}, Readable: true},
		// グローバルの DocumentRoot は、ドメイン名なし（グローバルの ServerName は付けない）
		{Path: "/var/www/html", Kinds: []string{"wordpress"}, Sources: []string{"apache", "scan"}, ServerNames: []string{}, Readable: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候補が違う:\n got: %+v\nwant: %+v", got, want)
	}
}

func TestDiscoverNothing(t *testing.T) {
	got := discover(t, t.TempDir())
	if data, _ := json.Marshal(got); string(data) != "[]" {
		t.Fatalf("空の配列にする: %s", data)
	}
	// 根が無くても、空の配列
	got = discover(t, filepath.Join(t.TempDir(), "missing"))
	if len(got) != 0 {
		t.Fatalf("unexpected: %+v", got)
	}
}

// 契約の JSON の形（キー名・空の配列・error は読めなかったときだけ）
func TestCandidateJSON(t *testing.T) {
	data, _ := json.Marshal(Candidate{Path: "/var/www/a", Kinds: []string{"wordpress"}, Sources: []string{"scan"}, ServerNames: []string{}, Readable: true})
	if want := `{"path":"/var/www/a","kinds":["wordpress"],"sources":["scan"],"server_names":[],"readable":true}`; string(data) != want {
		t.Fatalf("got %s", data)
	}
	data, _ = json.Marshal(Candidate{Path: "/var/www/a", Kinds: []string{"composer"}, Sources: []string{"nginx"}, ServerNames: []string{"example.com"}, Error: "permission_denied:/var/www/a/composer.lock"})
	if want := `{"path":"/var/www/a","kinds":["composer"],"sources":["nginx"],"server_names":["example.com"],"readable":false,"error":"permission_denied:/var/www/a/composer.lock"}`; string(data) != want {
		t.Fatalf("got %s", data)
	}
}

func TestDiscoverPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root は権限に関係なく読めるため")
	}
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), `http {
		server { server_name locked.example.com; root /home/bob/public_html; }
		server { server_name lock.example.com; root /var/www/lock; }
		server { server_name wp.example.com; root /var/www/wp; }
		server { server_name laravel.example.com; root /var/www/laravel/public; }
	}`)
	// 公開ディレクトリ（public）に入れなくても、親の目印は見る
	write(t, filepath.Join(root, "var/www/laravel/composer.lock"), "")
	os.MkdirAll(filepath.Join(root, "var/www/laravel/public"), 0o700)
	os.Chmod(filepath.Join(root, "var/www/laravel/public"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "var/www/laravel/public"), 0o755) })
	write(t, filepath.Join(root, "home/bob/public_html/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/lock/composer.lock"), "")
	write(t, filepath.Join(root, "var/www/lock/package-lock.json"), "")
	// wp-config.php は読めなくても（秘密を含むため）、本体の版のファイルが読めれば、読めるものとする
	write(t, filepath.Join(root, "var/www/wp/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/wp/wp-includes/version.php"), "")
	os.MkdirAll(filepath.Join(root, "var/www/wp/wp-content"), 0o755)
	// 本体の wp-includes に入れなければ、読むファイル（version.php）を読めない候補にする（wp-config.php は問わない）
	write(t, filepath.Join(root, "var/www/wpx/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/wpx/wp-includes/version.php"), "")
	os.Chmod(filepath.Join(root, "var/www/wpx/wp-includes"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "var/www/wpx/wp-includes"), 0o755) })

	for _, p := range []string{"var/www/lock/composer.lock", "var/www/wp/wp-config.php"} {
		os.Chmod(filepath.Join(root, p), 0)
	}
	os.Chmod(filepath.Join(root, "home/bob"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "home/bob"), 0o755) })

	got := discover(t, root)
	want := []Candidate{
		// 公開ディレクトリに入れなければ、目印は分からないが、読めない候補として送る
		{Path: "/home/bob/public_html", Kinds: []string{}, Sources: []string{"nginx"}, ServerNames: []string{"locked.example.com"}, Error: "permission_denied:/home/bob"},
		{Path: "/var/www/laravel", Kinds: []string{"composer"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"laravel.example.com"}, Readable: true},
		{Path: "/var/www/laravel/public", Kinds: []string{}, Sources: []string{"nginx"}, ServerNames: []string{"laravel.example.com"}, Error: "permission_denied:/var/www/laravel/public"},
		{Path: "/var/www/lock", Kinds: []string{"composer", "npm"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"lock.example.com"}, Error: "permission_denied:/var/www/lock/composer.lock"},
		{Path: "/var/www/wp", Kinds: []string{"wordpress"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"wp.example.com"}, Readable: true},
		{Path: "/var/www/wpx", Kinds: []string{"wordpress"}, Sources: []string{"scan"}, ServerNames: []string{}, Error: "permission_denied:/var/www/wpx/wp-includes/version.php"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候補が違う:\n got: %+v\nwant: %+v", got, want)
	}
}

// WordPress の目印: 本体（wp-includes）と、wp-config.php か wp-content のどちらか
func TestDiscoverWordPressMarkers(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "var/www/a/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/a/wp-includes/version.php"), "")
	write(t, filepath.Join(root, "var/www/b/wp-includes/version.php"), "")
	os.MkdirAll(filepath.Join(root, "var/www/b/wp-content"), 0o755)
	// 本体だけ（wp-content が無い）は、WordPress としない
	write(t, filepath.Join(root, "var/www/c/wp-includes/version.php"), "")
	write(t, filepath.Join(root, "var/www/d/pnpm-lock.yaml"), "")
	// wp-config.php だけ（本体が無い）は、WordPress としない
	write(t, filepath.Join(root, "var/www/e/wp-config.php"), "")

	got := discover(t, root)
	var paths []string
	for _, c := range got {
		paths = append(paths, c.Path+"="+strings.Join(c.Kinds, ","))
	}
	if want := []string{"/var/www/a=wordpress", "/var/www/b=wordpress", "/var/www/d=npm"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("got %v", paths)
	}
}

// よくある場所: 深さ3まで、大きなディレクトリ（node_modules・vendor・wp-content・releases など）には入らない
func TestDiscoverScanDepthAndSkip(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "var/www/a/b/c/composer.lock"), "")   // 深さ3
	write(t, filepath.Join(root, "var/www/a/b/c/d/composer.lock"), "") // 深さ4（探さない）
	for _, skip := range []string{"node_modules", "vendor", ".git", "cache", "storage", "releases"} {
		write(t, filepath.Join(root, "var/www/x", skip, "composer.lock"), "")
	}
	write(t, filepath.Join(root, "usr/share/nginx/html/package-lock.json"), "")
	write(t, filepath.Join(root, "home/carol/www/yarn.lock"), "")
	// よくある場所でない
	write(t, filepath.Join(root, "opt/app/composer.lock"), "")
	// ディレクトリを指すリンクは辿る（パスはリンクのまま）
	write(t, filepath.Join(root, "var/www/site/releases/2/composer.lock"), "")
	os.Symlink("releases/2", filepath.Join(root, "var/www/site/current"))

	got := discover(t, root)
	var paths []string
	for _, c := range got {
		paths = append(paths, c.Path)
	}
	want := []string{"/home/carol/www", "/usr/share/nginx/html", "/var/www/a/b/c", "/var/www/site/current"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("got %v", paths)
	}
}

// 上限: 候補は50件まで（設定で見つけたものを先に残す）、ドメイン名は20件まで
func TestDiscoverLimits(t *testing.T) {
	root := t.TempDir()
	var names []string
	for i := 0; i < 30; i++ {
		names = append(names, fmt.Sprintf("n%02d.example.com", i))
	}
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), "http { server { server_name "+strings.Join(names, " ")+"; root /srv/zzz/public; } }")
	write(t, filepath.Join(root, "srv/zzz/composer.lock"), "")
	for i := 0; i < 60; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("var/www/app%02d/composer.lock", i)), "")
	}

	got := discover(t, root)
	if len(got) != MaxCandidates {
		t.Fatalf("%d 件", len(got))
	}
	if got[0].Path != "/srv/zzz" || len(got[0].ServerNames) != MaxServerNames || got[0].ServerNames[0] != "n00.example.com" {
		t.Fatalf("設定で見つけたものを先にしない・ドメイン名を切らない: %+v", got[0])
	}
	if got[1].Path != "/var/www/app00" || got[MaxCandidates-1].Path != "/var/www/app48" {
		t.Fatalf("パスの順にしない: %s %s", got[1].Path, got[MaxCandidates-1].Path)
	}
}

// 時間切れなら、そこまでで止める（空の配列を返す）
func TestDiscoverTimeout(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "var/www/a/composer.lock"), "")
	got := (&Discoverer{Root: root, Timeout: time.Nanosecond}).Discover(context.Background())
	if got == nil || len(got) != 0 {
		t.Fatalf("unexpected: %+v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := (&Discoverer{Root: root, Timeout: time.Second}).Discover(ctx); got == nil {
		t.Fatal("nil を返した")
	}
}

// include の繰り返し・壊れた設定・引用符・注釈で止まらない
func TestDiscoverBrokenConfigs(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), `
# server { root /var/www/commented; }
include nginx.conf;
include /etc/nginx/loop/*.conf;
http {
	server {
		server_name "quoted.example.com" 'single.example.com'; root '/var/www/q';
		set $x "a;b{c}";
	}
	server { server_name unclosed.example.com; root /var/www/unclosed
}
}}}
server { root "/var/www/unterminated
`)
	write(t, filepath.Join(root, "etc/nginx/loop/a.conf"), "include /etc/nginx/loop/b.conf;\n")
	write(t, filepath.Join(root, "etc/nginx/loop/b.conf"), "include /etc/nginx/loop/a.conf;\nhttp { server { server_name loop.example.com; root /var/www/loop; } }\n")
	write(t, filepath.Join(root, "etc/apache2/apache2.conf"), "Include apache2.conf\n</VirtualHost>\n<VirtualHost *:80\nServerName \"broken.example.com\nDocumentRoot /var/www/apache\n<VirtualHost>\n")
	write(t, filepath.Join(root, "etc/httpd/conf/httpd.conf"), strings.Repeat("{", 100000)+"\n"+strings.Repeat("<IfModule x>\n", 1000))
	for _, dir := range []string{"q", "loop", "apache"} {
		write(t, filepath.Join(root, "var/www", dir, "composer.lock"), "")
	}

	got := discover(t, root)
	byPath := map[string]Candidate{}
	for _, c := range got {
		byPath[c.Path] = c
	}
	if c := byPath["/var/www/q"]; !reflect.DeepEqual(c.ServerNames, []string{"quoted.example.com", "single.example.com"}) || !reflect.DeepEqual(c.Sources, []string{"nginx", "scan"}) {
		t.Errorf("引用符を読まない: %+v", c)
	}
	if c := byPath["/var/www/loop"]; !reflect.DeepEqual(c.ServerNames, []string{"loop.example.com"}) {
		t.Errorf("include を辿らない: %+v", c)
	}
	if c := byPath["/var/www/apache"]; !reflect.DeepEqual(c.Sources, []string{"apache", "scan"}) {
		t.Errorf("閉じていない VirtualHost を読まない: %+v", c)
	}

	// 深すぎる { } でも止まらない
	deep := strings.Repeat("a {", 10000) + "server { root /x; }"
	pos := 0
	parseNginx(nginxTokens([]byte(deep)), &pos, 0)
}

func TestNormalizeHost(t *testing.T) {
	cases := map[string]string{
		"Example.COM":             "example.com",
		"www.example.com:8080":    "www.example.com",
		"https://example.com:443": "example.com",
		".example.com":            "example.com",
		"example.com.":            "example.com",
		"_":                       "",
		"*.example.com":           "",
		"www.*":                   "",
		"my_host.example.com":     "",
		"~^www\\.example\\.com$":  "",
		"":                        "",
		"$hostname":               "",
		"[::1]:80":                "",
		"例え.jp":                   "",
		"a..b":                    "",
	}
	for in, want := range cases {
		if got := normalizeHost(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestNginxTokens(t *testing.T) {
	toks := nginxTokens([]byte("root \"/a b\";# c\nlog_format x '$a {b}';\nset $v ${host}x;"))
	var got []string
	for _, t := range toks {
		if t.punct != 0 {
			got = append(got, string(t.punct))
		} else {
			got = append(got, t.text)
		}
	}
	want := []string{"root", "/a b", ";", "log_format", "x", "$a {b}", ";", "set", "$v", "${host}x", ";"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// 前回の探索がまだ終わっていなければ、探さずに nil を返す（送り先は前の候補を残す）
func TestDiscoverStillRunning(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "var/www/a/composer.lock"), "")
	d := &Discoverer{Root: root, Timeout: time.Second, running: make(chan struct{})}
	if got := d.Discover(context.Background()); got != nil {
		t.Fatalf("nil にしない: %+v", got)
	}
	// 終われば、また探す
	close(d.running)
	if got := d.Discover(context.Background()); len(got) != 1 || got[0].Path != "/var/www/a" {
		t.Fatalf("unexpected: %+v", got)
	}
}

// server の直下に root が無いときだけ、location / の直下の root を使う（ほかの location・if の中は読まない）
func TestDiscoverNginxLocationRoot(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), `http {
		server { server_name loc.example.com; location / { root /opt/loc/public; } }
		server { server_name both.example.com; root /opt/server; location / { root /opt/ignored; } }
		server { server_name other.example.com; location /app { root /opt/other; } location = / { root /opt/exact; } if ($x) { root /opt/if; } }
	}`)
	for _, dir := range []string{"loc", "server", "ignored", "other", "exact", "if"} {
		write(t, filepath.Join(root, "opt", dir, "composer.lock"), "")
	}
	var got []string
	for _, c := range discover(t, root) {
		got = append(got, c.Path+"="+strings.Join(c.ServerNames, ","))
	}
	if want := []string{"/opt/loc=loc.example.com", "/opt/server=both.example.com"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

// 本体の1つ上の階層に wp-config.php を置く構成: 本体のディレクトリだけを WordPress の候補にする。
// 1つ上に composer.lock などがあれば、その種類の候補として残し、readable は wp-config.php で判断しない
func TestDiscoverWPConfigAbove(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), `http {
		server { server_name corp.example.com; root /var/www/corp/wordpress; }
		server { server_name shop.example.com; root /var/www/shop/wp; }
	}`)
	write(t, filepath.Join(root, "var/www/corp/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/corp/wordpress/wp-includes/version.php"), "")
	os.MkdirAll(filepath.Join(root, "var/www/corp/wordpress/wp-content"), 0o755)
	write(t, filepath.Join(root, "var/www/shop/wp-config.php"), "")
	write(t, filepath.Join(root, "var/www/shop/composer.lock"), "")
	write(t, filepath.Join(root, "var/www/shop/wp/wp-includes/version.php"), "")
	os.MkdirAll(filepath.Join(root, "var/www/shop/wp/wp-content"), 0o755)
	if os.Geteuid() != 0 {
		// wp-config.php は、専用ユーザーで読めないのが正しい設定
		os.Chmod(filepath.Join(root, "var/www/corp/wp-config.php"), 0)
		os.Chmod(filepath.Join(root, "var/www/shop/wp-config.php"), 0)
	}

	got := discover(t, root)
	want := []Candidate{
		{Path: "/var/www/corp/wordpress", Kinds: []string{"wordpress"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"corp.example.com"}, Readable: true},
		{Path: "/var/www/shop", Kinds: []string{"composer"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"shop.example.com"}, Readable: true},
		{Path: "/var/www/shop/wp", Kinds: []string{"wordpress"}, Sources: []string{"nginx", "scan"}, ServerNames: []string{"shop.example.com"}, Readable: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候補が違う:\n got: %+v\nwant: %+v", got, want)
	}
}
