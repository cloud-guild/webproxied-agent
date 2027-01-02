package apps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const pluginHeader = "<?php\n/*\nPlugin Name: %s\nVersion: %s\n*/\n"

func header(name, version string) string {
	return strings.Replace(strings.Replace(pluginHeader, "%s", name, 1), "%s", version, 1)
}

// 読めたとき: 0件を含めて ok。主ファイルの無いプラグインのディレクトリは unrecognized、mu-plugins は直下の .php だけ
func TestWordPressDirsOK(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "wp-includes/version.php"), "<?php\n$wp_version = '6.8.1';\n")
	write(t, filepath.Join(dir, "wp-content/plugins/akismet/akismet.php"), header("Akismet", "5.3"))
	// 主ファイルの無いもの（消し残し）
	write(t, filepath.Join(dir, "wp-content/plugins/old-plugin/readme.txt"), "")
	os.MkdirAll(filepath.Join(dir, "wp-content/plugins/empty"), 0o755)
	// 直下の1ファイルだけのプラグインと、見出しの無い index.php
	write(t, filepath.Join(dir, "wp-content/plugins/hello.php"), header("Hello Dolly", "1.7.2"))
	write(t, filepath.Join(dir, "wp-content/plugins/index.php"), "<?php // Silence is golden.\n")
	// mu-plugins: 見出しのあるものはパッケージに、無いものも数に入れる。サブディレクトリの中は読まない
	write(t, filepath.Join(dir, "wp-content/mu-plugins/akismet.php"), header("Loader", "1.0"))
	write(t, filepath.Join(dir, "wp-content/mu-plugins/plain.php"), "<?php\nrequire __DIR__.'/sub/x.php';\n")
	write(t, filepath.Join(dir, "wp-content/mu-plugins/sub/x.php"), header("Sub", "2.0"))
	// themes: style.css の無いものは、数に入れないが、読めないものではない
	write(t, filepath.Join(dir, "wp-content/themes/twentytwentyfive/style.css"), "/*\nTheme Name: Twenty Twenty-Five\nVersion: 1.2\n*/\n")
	os.MkdirAll(filepath.Join(dir, "wp-content/themes/broken"), 0o755)

	app := collectDir(dir)
	if app.Error != nil {
		t.Fatalf("unexpected error: %s", *app.Error)
	}
	want := &WordPress{
		Plugins:   WPDir{Dir: "wp-content/plugins", Status: "ok", Count: 2, Unrecognized: 2},
		MuPlugins: WPDir{Dir: "wp-content/mu-plugins", Status: "ok", Count: 2},
		Themes:    WPDir{Dir: "wp-content/themes", Status: "ok", Count: 1},
	}
	if !reflect.DeepEqual(app.WordPress, want) {
		t.Fatalf("got %+v", app.WordPress)
	}
	// mu-plugins は must_use を付け、同じ名前のプラグインとは別にする
	wantPkgs := []Package{
		{"wordpress-core", "wordpress", "6.8.1", true, false, false},
		{"wordpress-plugin", "akismet", "1.0", true, false, true},
		{"wordpress-plugin", "akismet", "5.3", true, false, false},
		{"wordpress-plugin", "hello", "1.7.2", true, false, false},
		{"wordpress-theme", "twentytwentyfive", "1.2", true, false, false},
	}
	if !reflect.DeepEqual(app.Packages, wantPkgs) {
		t.Fatalf("got %+v", app.Packages)
	}

	data, _ := json.Marshal(app)
	for _, s := range []string{
		`"wordpress":{"plugins":{"dir":"wp-content/plugins","status":"ok","count":2,"unrecognized":2},"mu_plugins":{"dir":"wp-content/mu-plugins","status":"ok","count":2},"themes":{"dir":"wp-content/themes","status":"ok","count":1}}`,
		`{"ecosystem":"wordpress-plugin","name":"akismet","version":"1.0","direct":true,"dev":false,"must_use":true}`,
		`{"ecosystem":"wordpress-plugin","name":"akismet","version":"5.3","direct":true,"dev":false}`,
	} {
		if !strings.Contains(string(data), s) {
			t.Fatalf("JSON に %s が無い: %s", s, data)
		}
	}
}

// ディレクトリが無いとき（ディレクトリでないものを含む）は not_found。空のディレクトリは ok の0件
func TestWordPressDirsNotFound(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "wp-includes/version.php"), "<?php\n$wp_version = '6.8.1';\n")
	write(t, filepath.Join(dir, "wp-content/themes"), "not a directory")
	os.MkdirAll(filepath.Join(dir, "wp-content/mu-plugins"), 0o755)

	app := collectDir(dir)
	data, _ := json.Marshal(app.WordPress)
	if want := `{"plugins":{"dir":"wp-content/plugins","status":"not_found","count":0},"mu_plugins":{"dir":"wp-content/mu-plugins","status":"ok","count":0},"themes":{"dir":"wp-content/themes","status":"not_found","count":0}}`; string(data) != want {
		t.Fatalf("got %s", data)
	}
	if app.Error != nil {
		t.Fatalf("無いディレクトリは、読めないものとしない: %s", *app.Error)
	}

	// wp-content も無ければ、本体の版だけで WordPress とし、3つとも not_found
	dir2 := t.TempDir()
	write(t, filepath.Join(dir2, "wp-includes/version.php"), "<?php\n$wp_version = '6.8.1';\n")
	if app := collectDir(dir2); app.WordPress == nil || app.WordPress.Plugins.Status != "not_found" || app.WordPress.Themes.Status != "not_found" {
		t.Fatalf("got %+v", app.WordPress)
	}
}

// 読めないものがあれば error と最初の理由。読めたものは数に入れる。読めないプラグインは unrecognized にしない
func TestWordPressDirsError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root は権限に関係なく読めるため")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "wp-includes/version.php"), "<?php\n$wp_version = '6.8.1';\n")
	write(t, filepath.Join(dir, "wp-content/plugins/akismet/akismet.php"), header("Akismet", "5.3"))
	write(t, filepath.Join(dir, "wp-content/plugins/locked/locked.php"), header("Locked", "1.0"))
	os.Chmod(filepath.Join(dir, "wp-content/plugins/locked"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "wp-content/plugins/locked"), 0o755) })
	os.MkdirAll(filepath.Join(dir, "wp-content/mu-plugins"), 0o755)
	os.Chmod(filepath.Join(dir, "wp-content/mu-plugins"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "wp-content/mu-plugins"), 0o755) })
	write(t, filepath.Join(dir, "wp-content/themes/a/style.css"), "/*\nVersion: 1.0\n*/\n")
	write(t, filepath.Join(dir, "wp-content/themes/b/style.css"), "/*\nVersion: 2.0\n*/\n")
	os.Chmod(filepath.Join(dir, "wp-content/themes/b/style.css"), 0)

	app := collectDir(dir)
	want := &WordPress{
		Plugins:   WPDir{Dir: "wp-content/plugins", Status: "error", Error: "permission_denied:wp-content/plugins/locked/locked.php", Count: 1},
		MuPlugins: WPDir{Dir: "wp-content/mu-plugins", Status: "error", Error: "permission_denied:wp-content/mu-plugins", Count: 0},
		Themes:    WPDir{Dir: "wp-content/themes", Status: "error", Error: "permission_denied:wp-content/themes/b/style.css", Count: 1},
	}
	if !reflect.DeepEqual(app.WordPress, want) {
		t.Fatalf("got %+v", app.WordPress)
	}
	if app.Error == nil {
		t.Fatal("アプリの error にも、読めなかった理由を入れる")
	}

	// プラグインのディレクトリ自体に入れない
	os.Chmod(filepath.Join(dir, "wp-content/plugins"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "wp-content/plugins"), 0o755) })
	app = collectDir(dir)
	if got := app.WordPress.Plugins; got != (WPDir{Dir: "wp-content/plugins", Status: "error", Error: "permission_denied:wp-content/plugins"}) {
		t.Fatalf("got %+v", got)
	}
}

// WordPress でないディレクトリには、wordpress のキーを付けない
func TestWordPressDirsAbsent(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "composer.lock"), `{"packages":[],"packages-dev":[]}`)
	data, _ := json.Marshal(collectDir(dir))
	if strings.Contains(string(data), `"wordpress"`) {
		t.Fatalf("got %s", data)
	}
}

func TestWordPressDirsOutsideLinks(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "wp")
	write(t, filepath.Join(dir, "wp-includes/version.php"), "<?php\n$wp_version = '6.8.1';\n")
	write(t, filepath.Join(dir, "wp-content/plugins/akismet/akismet.php"), header("Akismet", "5.3"))
	write(t, filepath.Join(dir, "wp-content/themes/a/style.css"), "/*\nVersion: 1.0\n*/\n")
	write(t, filepath.Join(base, "shared/seo/seo.php"), header("SEO", "2.0"))
	write(t, filepath.Join(base, "shared/b/style.css"), "/*\nVersion: 2.0\n*/\n")
	for link, target := range map[string]string{
		"wp-content/plugins/seo":  "../../../shared/seo",
		"wp-content/plugins/copy": "akismet",
		"wp-content/plugins/gone": "../../../shared/gone",
		"wp-content/themes/b":     filepath.Join(base, "shared/b"),
		"wp-content/themes/a.php": filepath.Join(base, "shared/b/style.css"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	app := collectDir(dir)
	want := &WordPress{
		Plugins:   WPDir{Dir: "wp-content/plugins", Status: "error", Error: "outside:wp-content/plugins/seo", Count: 2},
		MuPlugins: WPDir{Dir: "wp-content/mu-plugins", Status: "not_found"},
		Themes:    WPDir{Dir: "wp-content/themes", Status: "error", Error: "outside:wp-content/themes/b", Count: 1},
	}
	if !reflect.DeepEqual(app.WordPress, want) {
		t.Fatalf("got %+v", app.WordPress)
	}
	wantPkgs := []Package{
		{"wordpress-core", "wordpress", "6.8.1", true, false, false},
		{"wordpress-plugin", "akismet", "5.3", true, false, false},
		{"wordpress-plugin", "copy", "5.3", true, false, false},
		{"wordpress-theme", "a", "1.0", true, false, false},
	}
	if app.Error != nil || !reflect.DeepEqual(app.Packages, wantPkgs) {
		t.Fatalf("got %v %+v", app.Error, app.Packages)
	}

	if os.Geteuid() == 0 {
		return
	}
	os.Remove(filepath.Join(dir, "wp-content/plugins/seo"))
	if err := os.Symlink("../../../locked/seo", filepath.Join(dir, "wp-content/plugins/seo")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "locked/seo"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(base, "locked"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(base, "locked"), 0o755) })
	if got := collectDir(dir).WordPress.Plugins; got.Status != "error" || got.Error != "permission_denied:wp-content/plugins/seo" {
		t.Fatalf("got %+v", got)
	}
}
