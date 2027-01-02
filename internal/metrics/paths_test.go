package metrics

import (
	"strings"
	"testing"
)

func TestTemplatePaths(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{`unlink() "/var/cache/nginx/wp/a/5c/5f4dcc3b5aa765d61d8327deb882c5ca" failed (2: No such file or directory)`,
			`unlink() "/var/cache/nginx/wp/<hex>" failed (2: No such file or directory)`},
		{`unlink() "/var/cache/nginx/wp/5/12/5f4dcc3b5aa765d61d8327deb882c512" failed (2: No such file or directory)`,
			`unlink() "/var/cache/nginx/wp/<hex>" failed (2: No such file or directory)`},
		{`rename() "/var/cache/nginx/wp/a/5c/5f4dcc3b5aa765d61d8327deb882c5ca.0000000123" to "/var/cache/nginx/wp/a/5c/5f4dcc3b5aa765d61d8327deb882c5ca" failed (13: Permission denied)`,
			`rename() "/var/cache/nginx/wp/<hex>.<n>" to "/var/cache/nginx/wp/<hex>" failed (13: Permission denied)`},
		{`open() "/var/lib/nginx/tmp/proxy/3/45/0000123453" failed (13: Permission denied) while reading upstream, client: 192.0.2.1, server: example.com, request: "GET /a/123?x=1 HTTP/1.1", upstream: "fastcgi://unix:/run/php-fpm/www.sock:", host: "example.com", referrer: "https://example.com/a?b=c"`,
			`open() "/var/lib/nginx/tmp/proxy/<n>/<n>/<n>" failed (13: Permission denied) while reading upstream, client: <ip>, server: <host>, request: "GET /a/<n> HTTP/<n>", upstream: <str>, host: <str>, referrer: <str>`},
		{`open() "/var/www/html/x.php?token=abc&id=3" failed (2: No such file or directory)`,
			`open() "/var/www/html/x.php?<query>" failed (2: No such file or directory)`},
		{`cannot load certificate key "/etc/letsencrypt/live/example.com/privkey.pem": x`,
			`cannot load certificate key "/etc/letsencrypt/live/example.com/privkey.pem": x`},
		{`PHP Warning:  require(): Failed opening required '/var/www/html/wp-content/plugins/foo/OAuth2Client.php' (include_path='.:/usr/share/php') in /var/www/a.php on line 3`,
			`PHP Warning: require(): Failed opening required '/var/www/html/wp-content/plugins/foo/OAuth2Client.php' (include_path=<str>) in /var/www/a.php on line <n>`},
		{`can't open '/var/www/a.php' or "foo" or 'bar'`, `can't open '/var/www/a.php' or <str> or <str>`},
		{`x '/' y`, `x '/' y`},
		{`x "/tmp/phpAbC12x" y`, `x "/tmp/php<str>" y`},
		{`x "/var/tmp/phpAbC12x" y`, `x "/var/tmp/php<str>" y`},
		{`x "/tmp/phpabcdef" y`, `x "/tmp/php<str>" y`},
		{`x "/var/www/wp-content/temp/report-Ab3dE9.tmp" y`, `x "/var/www/wp-content/temp/report-<str>.tmp" y`},
		{`x "/tmp/systemd-private-0123456789abcdef0123456789abcdef-nginx.service-Xy12Zw/tmp" y`,
			`x "/tmp/systemd-private-<hex>-nginx.service-<str>/tmp" y`},
		{`x "/var/lib/php/sessions/sess_0k3v9qslm2tb7r8ypa4nc5s1hj" y`, `x "/var/lib/php/sessions/sess_<str>" y`},
		{`PHP Warning:  session_start(): open(/var/lib/php/sessions/sess_0k3v9qslm2tb7r8ypa4nc5s1hj, O_RDWR) failed: Permission denied (13)`,
			`PHP Warning: session_start(): open(/var/lib/php/sessions/sess_<str>, O_RDWR) failed: Permission denied (<n>)`},
		{`sess_regenerate_id() failed`, `sess_regenerate_id() failed`},
		{`x "/home/taro/www/a.php" "/Users/taro/a" "/home2/taro/a" "/var/mail/taro" "/var/spool/cron/crontabs/taro" "/~taro/a" "/root/a" y`,
			`x "/home/<user>/www/a.php" "/Users/<user>/a" "/home2/<user>/a" "/var/mail/<user>" "/var/spool/cron/crontabs/<user>" "/~<user>/a" "/root/a" y`},
		{`x "/a/taro@example.com/b" "/x/550e8400-e29b-41d4-a716-446655440000" "/a/192.0.2.1/b" "/a/2001:db8::1/b" "/a/Zk3vQ9xLm2Tb7RwYp4Nc8s-H" y`,
			`x "/a/<email>/b" "/x/<uuid>" "/a/<ip>/b" "/a/<ip>/b" "/a/<str>" y`},
		{`x "/a/user_09012345678.pdf" "/a/backup20261207.sql" "/a/cache_5f4dcc3b5aa765d61d8327deb882cf99" "/a/0k3v9qslm2tb7r8ypa4nc5s1hj" y`,
			`x "/a/user_<n>.pdf" "/a/backup<n>.sql" "/a/cache_<hex>" "/a/<str>" y`},
		{`x "/up/山田太郎_履歴書.pdf" "/up/%E5%B1%B1%E7%94%B0.pdf" y`, `x "/up/<str>.pdf" "/up/<str>.pdf" y`},
		{`x "/var/lib/mysql/wp/#sql-ib123-456.ibd" y`, `x "/var/lib/mysql/wp/#sql<str>.ibd" y`},
		{`password is '/hunter2' pass: "/x" user '/taro' 'token' => '/abc' y`, `password is <str> pass: <str> user <str> <str> => <str> y`},
		{`password "/aB3xK9fQ2+zT7/wE5r" key "/aB3xK9fQ2/wE5rT8uZ1" y`, `password <str> key <str> y`},
		{`x "/a b" "/a=b" "/a://b" "//host/a" "a/b" "/a;b" y`, `x <str> <str> <str> <str> <str> <str> y`},
		{`SQLSTATE[23000]: Duplicate entry '/members/taro' for key 'slug'`, `SQLSTATE[<n>]: Duplicate entry <str> for key <str>`},
		{`query SELECT * FROM wp_posts WHERE path = '/members/taro'`, `query SELECT * FROM wp_posts WHERE path = <str>`},
		{`a (2: No) (110: x) (1234: x) (12: 34) (3) (1.2: x) 5: x`, `a (2: No) (110: x) (<n>: x) (<n>: <n>) (<n>) (<n>: x) <n>: x`},
	} {
		if got := Template(tt.in, false, true, false); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}
}

func TestPathsBySoftware(t *testing.T) {
	const path = `"/var/www/members/a"`
	for _, tt := range []struct {
		software, kind, line, want string
	}{
		{"nginx", "error", `2026/12/07 10:00:00 [crit] 12#12: *3 open() ` + path + ` failed (2: No such file or directory)`,
			`[{"template":"open() \"/var/www/members/a\" failed (2: No such file or directory)","level":"crit","count":1}]`},
		{"php", "error", `[07-Dec-2026 10:00:00 UTC] PHP Warning:  x ` + path, `[{"template":"PHP Warning: x \"/var/www/members/a\"","level":"warning","count":1}]`},
		{"php", "error", `#1 /var/www/a.php(3): login('/members/taro')`, `[{"template":"#<n> /var/www/a.php(<n>): login(<str>)","level":null,"count":1}]`},
		{"mariadb", "slow", `WHERE url = '/members/taro'`, `[{"template":"WHERE url = <str>","level":null,"count":1}]`},
		{"mariadb", "slow", `'/members/taro', 1`, `[{"template":"<str>, ...","level":null,"count":1}]`},
		{"system", "auth", `Dec  7 10:00:00 web sshd[1]: x ` + path + ` (2: No such file)`, `[{"template":"sshd[<n>]: x <str> (<n>: No such file)","level":null,"count":1}]`},
		{"system", "system", `Dec  7 10:00:00 web app[1]: x ` + path + ` (2: No such file)`, `[{"template":"app[<n>]: x <str> (<n>: No such file)","level":null,"count":1}]`},
	} {
		if got := patternsOf(t, tt.software, tt.kind, tt.line); got != tt.want {
			t.Errorf("%s %s\n got  %s\n want %s", tt.software, tt.kind, got, tt.want)
		}
	}
}

func FuzzTemplatePaths(f *testing.F) {
	f.Add("/var/cache/nginx/a/5c/5f4dcc3b5aa765d61d8327deb882c5ca?x=1")
	f.Add("/home/taro/#sql-1.ibd")
	f.Fuzz(func(t *testing.T, path string) {
		got := Template(`x "`+path+`" '`+path+`' (2: No)`, false, true, false)
		if len([]rune(got)) > maxTemplate || strings.ContainsAny(got, "\n\r\x00") && !strings.ContainsAny(path, "\x00") {
			t.Fatalf("got %q", got)
		}
	})
}

func BenchmarkTemplatePath(b *testing.B) {
	line := `unlink() "/var/cache/nginx/wp/a/5c/5f4dcc3b5aa765d61d8327deb882c5ca" failed (2: No such file or directory) while reading upstream, client: 192.0.2.1, server: example.com, request: "GET /a HTTP/1.1"`
	for b.Loop() {
		Template(line, false, true, false)
	}
}
