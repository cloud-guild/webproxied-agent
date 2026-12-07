package apps

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func discoverLogs(t *testing.T, root string) []LogCandidate {
	t.Helper()
	_, logs := (&Discoverer{Root: root, Timeout: 10 * time.Second}).DiscoverAll(context.Background())
	if logs == nil {
		t.Fatal("nil を返した（空の配列にする）")
	}

	return logs
}

func strp(s string) *string { return &s }

// RHEL 系: nginx の log_format・server の中のログ、httpd の相対パス（logs → /var/log/httpd）・VirtualHost のログ、よくある場所
func TestDiscoverLogsRHEL(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/nginx/nginx.conf"), `error_log /var/log/nginx/error.log;
http {
    log_format  main  '$remote_addr - $remote_user [$time_local] "$request" '
                      '$status $body_bytes_sent "$http_referer" '
                      '"$http_user_agent" "$http_x_forwarded_for"';
    log_format json escape=json '{"time":"$time_local","status":$status}';
    access_log  /var/log/nginx/access.log  main;
    include /etc/nginx/conf.d/*.conf;
}`)
	write(t, filepath.Join(root, "etc/nginx/conf.d/shop.conf"), `server {
    access_log /var/log/nginx/shop.access.log json buffer=32k;
    error_log /var/log/nginx/shop.error.log warn;
    server_name shop.example.jp www.shop.example.jp;
    location /api { access_log /var/log/nginx/api.access.log; }
    location /static { access_log off; }
    access_log syslog:server=192.0.2.1;
    access_log /var/log/nginx/$host.log;
}`)
	write(t, filepath.Join(root, "etc/httpd/conf/httpd.conf"), `ServerRoot "/etc/httpd"
ErrorLog "logs/error_log"
<IfModule log_config_module>
    LogFormat "%h %l %u %t \"%r\" %>s %b \"%{Referer}i\" \"%{User-Agent}i\"" combined
    LogFormat "%h %l %u %t \"%r\" %>s %b" common
    CustomLog "logs/access_log" combined
</IfModule>
IncludeOptional conf.d/*.conf`)
	write(t, filepath.Join(root, "etc/httpd/conf.d/app.conf"), `<VirtualHost *:80>
    ServerName app.example.jp
    CustomLog /var/log/httpd/app_access_log "%v %h %t \"%r\" %>s %b"
    CustomLog /var/log/httpd/json_access_log "{\"host\":\"%h\"}"
    ErrorLog "|/usr/sbin/rotatelogs /var/log/httpd/app_error_log 86400"
</VirtualHost>`)
	if err := os.Symlink("../../var/log/httpd", filepath.Join(root, "etc/httpd/logs")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		"var/log/nginx/access.log", "var/log/nginx/error.log", "var/log/nginx/shop.access.log", "var/log/nginx/api.access.log",
		// 入れ替えた古いもの・名前で種類が分からないものは、よくある場所でも候補にしない
		"var/log/nginx/access.log-20261201", "var/log/nginx/access.log.1", "var/log/nginx/other.log",
		"var/log/httpd/access_log", "var/log/httpd/error_log", "var/log/httpd/ssl_access_log", "var/log/httpd/app_access_log",
	} {
		write(t, filepath.Join(root, f), "")
	}

	got := discoverLogs(t, root)
	shop := []string{"shop.example.jp", "www.shop.example.jp"}
	app := []string{"app.example.jp"}
	want := []LogCandidate{
		// 設定から見つけたもの（パスの順）。相対パスの logs/ は、リンクの先の /var/log/httpd にする
		{Software: "apache", Kind: "access", Path: "/var/log/httpd/access_log", Format: strp("combined"), Readable: true, ServerNames: []string{}},
		// 独自の形式でも、状態のコードの位置が combined と同じなら数えられる
		{Software: "apache", Kind: "access", Path: "/var/log/httpd/app_access_log", Format: strp("combined"), Readable: true, ServerNames: app},
		{Software: "apache", Kind: "error", Path: "/var/log/httpd/error_log", Readable: true, ServerNames: []string{}},
		// 数えられない独自の形式は null
		{Software: "apache", Kind: "access", Path: "/var/log/httpd/json_access_log", Error: strp("not_found:/var/log/httpd/json_access_log"), ServerNames: app},
		{Software: "nginx", Kind: "access", Path: "/var/log/nginx/access.log", Format: strp("combined"), Readable: true, ServerNames: []string{}},
		{Software: "nginx", Kind: "access", Path: "/var/log/nginx/api.access.log", Format: strp("combined"), Readable: true, ServerNames: shop},
		{Software: "nginx", Kind: "error", Path: "/var/log/nginx/error.log", Readable: true, ServerNames: []string{}},
		{Software: "nginx", Kind: "access", Path: "/var/log/nginx/shop.access.log", Readable: true, ServerNames: shop},
		{Software: "nginx", Kind: "error", Path: "/var/log/nginx/shop.error.log", Error: strp("not_found:/var/log/nginx/shop.error.log"), ServerNames: shop},
		// よくある場所だけで見つけたもの（形式は分からない）
		{Software: "apache", Kind: "access", Path: "/var/log/httpd/ssl_access_log", Readable: true, ServerNames: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("候補が違う:\n%s", gotJSON)
	}
}

// Debian・Ubuntu: ${APACHE_LOG_DIR}（envvars）、/var/log の外のログ、読めないログ
func TestDiscoverLogsDebian(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/apache2/envvars"), "export APACHE_RUN_USER=www-data\nexport APACHE_LOG_DIR=/var/log/apache2$SUFFIX\n")
	write(t, filepath.Join(root, "etc/apache2/apache2.conf"), `ErrorLog ${APACHE_LOG_DIR}/error.log
LogFormat "%h %l %u %t \"%r\" %>s %O \"%{Referer}i\" \"%{User-Agent}i\"" combined
LogFormat "%v:%p %h %l %u %t \"%r\" %>s %O" vhost_combined
IncludeOptional sites-enabled/*.conf`)
	write(t, filepath.Join(root, "etc/apache2/sites-enabled/blog.conf"), `<VirtualHost *:443>
    ServerName blog.example.com
    ServerAlias www.blog.example.com
    CustomLog ${APACHE_LOG_DIR}/blog_access.log vhost_combined
    CustomLog ${OTHER_DIR}/x.log combined
    ErrorLog /srv/blog/logs/error.log
</VirtualHost>`)
	write(t, filepath.Join(root, "var/log/apache2/error.log"), "")
	write(t, filepath.Join(root, "var/log/apache2/blog_access.log"), "")
	write(t, filepath.Join(root, "srv/blog/logs/error.log"), "")
	if os.Geteuid() != 0 {
		os.Chmod(filepath.Join(root, "var/log/apache2/blog_access.log"), 0)
	}

	got := discoverLogs(t, root)
	blog := []string{"blog.example.com", "www.blog.example.com"}
	want := []LogCandidate{
		{Software: "apache", Kind: "error", Path: "/srv/blog/logs/error.log", Error: strp("not_allowed:/srv/blog/logs/error.log"), ServerNames: blog},
		{Software: "apache", Kind: "access", Path: "/var/log/apache2/blog_access.log", Format: strp("combined"), Readable: true, ServerNames: blog},
		{Software: "apache", Kind: "error", Path: "/var/log/apache2/error.log", Readable: true, ServerNames: []string{}},
	}
	if os.Geteuid() != 0 {
		want[1].Readable, want[1].Error = false, strp("permission_denied:/var/log/apache2/blog_access.log")
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("候補が違う:\n%s", gotJSON)
	}
}

func TestDiscoverLogsNothing(t *testing.T) {
	if data, _ := json.Marshal(discoverLogs(t, t.TempDir())); string(data) != "[]" {
		t.Fatalf("空の配列にする: %s", data)
	}
}

// 契約の JSON の形（format・error は null になりうる）
func TestLogCandidateJSON(t *testing.T) {
	data, _ := json.Marshal(LogCandidate{Software: "nginx", Kind: "error", Path: "/var/log/nginx/error.log", Readable: true, ServerNames: []string{}})
	if want := `{"software":"nginx","kind":"error","path":"/var/log/nginx/error.log","format":null,"readable":true,"error":null,"server_names":[]}`; string(data) != want {
		t.Fatalf("got %s", data)
	}
}

func TestFormatLabel(t *testing.T) {
	cases := []struct {
		name, def string
		want      *string
	}{
		{"combined", "", strp("combined")},
		{"common", "", strp("common")},
		{"main", "", nil},
		{"main", `$remote_addr - $remote_user [$time_local] "$request" $status $body_bytes_sent`, strp("combined")},
		{"", `%h %l %u %t "%r" %s %b`, strp("combined")},
		// 組み込みの名前を、数えられない形に定義し直したもの
		{"combined", `{"t":"$time_local","s":$status}`, nil},
		{"", `%h %>s %r`, nil},
	}
	for _, c := range cases {
		if got := formatLabel(c.name, c.def); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %q: got %v", c.name, c.def, got)
		}
	}
}
