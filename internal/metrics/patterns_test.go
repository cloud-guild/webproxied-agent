package metrics

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTemplate(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		users    bool
	}{
		// 日時・IPアドレス（v4・v6・ポート付き）・数字の並び
		{in: "client 192.0.2.1:5678 and 2001:db8::1 and [fe80::1]:443 at 2026-12-07 10:00:00 took 1.25s",
			want: "client <ip> and <ip> and [<ip>]:<n> at <time> took <n>s"},
		// nginx の上流のタイムアウト（Issue の例）
		{in: `upstream timed out (110: Connection timed out) while reading response header from upstream, client: 192.0.2.1, server: example.com, request: "GET /wp-admin/admin-ajax.php?action=x&id=5 HTTP/1.1", upstream: "fastcgi://unix:/run/php-fpm/www.sock:", host: "example.com"`,
			want: `upstream timed out (110: Connection timed out) while reading response header from upstream, client: <ip>, server: <host>, request: "GET /wp-admin/admin-ajax.php HTTP/<n>", upstream: <str>, host: <str>`},
		// リクエストのパスの数字・UUID・16進数の列
		{in: `request: "POST /api/v1/orders/123/items/550e8400-e29b-41d4-a716-446655440000/abc123def456 HTTP/2.0"`,
			want: `request: "POST /api/v1/orders/<n>/items/<uuid>/<hex> HTTP/<n>"`},
		// メールアドレス・URL・クエリ文字列・引用符（' ' も）。語の途中の ' は引用符でない
		{in: "can't send to taro.yamada+x@example.co.jp via https://mail.example.com/x?a=1, file /index.php?id=3 'secret value' ok?",
			want: "can't send to <email> via <url>, file /index.php?<query> <str> ok?"},
		// 16進数（0x…・英字と数字の混ざった長い列）。英字に続く数字（AH01075・php8.2）は残す
		{in: "[0x00007f3a2b] AH01075: php8.2-fpm token deadbeef12345678 accessed defaced 1234567890",
			want: "[<hex>] AH01075: php8.2-fpm token <hex> accessed defaced <n>"},
		// PHP
		{in: "PHP Warning:  Undefined array key \"user_email\" in /var/www/html/wp-content/plugins/foo/bar.php on line 123",
			want: "PHP Warning: Undefined array key <str> in /var/www/html/wp-content/plugins/foo/bar.php on line <n>"},
		{in: "PHP Fatal error:  Allowed memory size of 134217728 bytes exhausted (tried to allocate 20480 bytes) in /home/taro/www/a.php on line 9",
			want: "PHP Fatal error: Allowed memory size of <n> bytes exhausted (tried to allocate <n> bytes) in /home/<user>/www/a.php on line <n>"},
		// MariaDB（引用符の中の、データベース・ユーザー）と、SQL の値の並び
		{in: "Aborted connection 123 to db: 'wp' user: 'wpuser' host: 'localhost' (Got timeout reading communication packets)",
			want: "Aborted connection <n> to db: <str> user: <str> host: <str> (Got timeout reading communication packets)"},
		{in: "SELECT * FROM wp_posts WHERE ID IN (1, 2, 3) AND post_title = 'x' LIMIT 10;",
			want: "SELECT * FROM wp_posts WHERE ID IN (<n>, ...) AND post_title = <str> LIMIT <n>;"},
		// パスワードなど・コマンド
		{in: "login password=hunter2 token=abc&x=1 api_key=k",
			want: "login password=<str> token=<str>&x=<n> api_key=<str>"},
		{in: "CRON[123]: (root) CMD (mysqldump -pSecret db > /tmp/x)", want: "CRON[<n>]: (root) CMD (<str>"},
		// 認証のログ（ユーザー名を伏せる）
		{in: "sshd[1]: Failed password for invalid user admin from 192.0.2.1 port 50000 ssh2", users: true,
			want: "sshd[<n>]: Failed password for invalid user <user> from <ip> port <n> ssh2"},
		{in: "sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2", users: true,
			want: "sshd[<n>]: Failed password for <user> from <ip> port <n> ssh2"},
		{in: "sshd[1]: Accepted publickey for ec2-user from 198.51.100.1 port 50003 ssh2: ED25519 SHA256:abc", users: true,
			want: "sshd[<n>]: Accepted publickey for <user> from <ip> port <n> ssh2: ED25519 SHA256:abc"},
		{in: "sudo[5]:     bob : 3 incorrect password attempts ; TTY=pts/0 ; PWD=/home/bob ; USER=root ; COMMAND=/bin/cat /etc/shadow", users: true,
			want: "sudo[<n>]: <user> : <n> incorrect password attempts ; TTY=pts/<n> ; PWD=<user> ; USER=<user> ; COMMAND=<str>"},
		{in: "pam_unix(sudo:auth): authentication failure; logname=bob uid=1000 euid=0 tty=/dev/pts/0 ruser=bob rhost=  user=bob", users: true,
			want: "pam_unix(sudo:auth): authentication failure; logname=<user> uid=<n> euid=<n> tty=/dev/pts/<n> ruser=<user> rhost= user=<user>"},
		{in: "sshd[1]: Connection closed by authenticating user root 2001:db8::1 port 50002 [preauth]", users: true,
			want: "sshd[<n>]: Connection closed by authenticating user <user> <ip> port <n> [preauth]"},
		// システムのログ（MAC アドレス）
		{in: "kernel: [UFW BLOCK] IN=eth0 OUT= MAC=52:54:00:12:34:56:6a:7b:8c:9d:ae:bf:08:00 SRC=203.0.113.5",
			want: "kernel: [UFW BLOCK] IN=eth0 OUT= MAC=<mac> SRC=<ip>"},
		{in: "kernel: [UFW BLOCK] IN=eth0 OUT= MAC=0a:1b:2c:3d:4e:5f:6a:7b:8c:9d:ae:bf:08:00 SRC=203.0.113.5 DST=10.0.0.1",
			want: "kernel: [UFW BLOCK] IN=eth0 OUT= MAC=<mac> SRC=<ip> DST=<ip>"},
		{in: "kernel: Out of memory: Killed process 1234 (php-fpm) total-vm:1000kB, anon-rss:20kB", users: true,
			want: "kernel: Out of memory: Killed process <n> (php-fpm) total-vm:<n>kB, anon-rss:<n>kB"},
	} {
		if got := Template(tt.in, tt.users, !tt.users, false); got != tt.want {
			t.Errorf("Template(%q)\n got  %q\n want %q", tt.in, got, tt.want)
		}
	}

	// 長さは500文字まで（壊れた UTF-8 は置き換える）
	long := Template(strings.Repeat("あ", 600)+"\xff", false, true, false)
	if utf8.RuneCountInString(long) != maxTemplate || !utf8.ValidString(long) {
		t.Fatalf("got %d", utf8.RuneCountInString(long))
	}
}

func TestRequestPath(t *testing.T) {
	for in, want := range map[string]string{
		"/":                                                         "/",
		"/wp-login.php?redirect_to=/wp-admin":                       "/wp-login.php",
		"/2026/12/07/hello-world/#c1":                               "/<n>/<n>/<n>/hello-world/",
		"/user/taro@example.com/profile":                            "/user/<email>/profile",
		"/assets/app.3f9a2b7c1d.js":                                 "/assets/app.<hex>.js",
		"/user/taro%40example.com/profile":                          "/user/<email>/profile",
		"/invite/Zk3vQ9xLm2Tb7RwYp4Nc8s-H":                          "/invite/<str>",
		"/About-Our-Company-Since-2026":                             "/About-Our-Company-Since-<n>",
		"/wp-content/plugins/contact-form-7/":                       "/wp-content/plugins/contact-form-<n>/",
		"http://example.com/proxy":                                  "<url>",
		"*":                                                         "*",
		"/reset_5f4dcc3b5aa765d61d8327deb882cf99":                   "/reset_<hex>",
		"/member/id09012345678/v2":                                  "/member/id<n>/v2",
		"/member_09012345678/image_12.png":                          "/member_<n>/image_12.png",
		"/reset/0k3v9qslm2tb7r8ypa4nc5s1hj":                         "/reset/<str>",
		"/" + strings.Repeat("a", 285) + "/taro.yamada@example.com": "/" + strings.Repeat("a", 285) + "/<email>",
		"/" + strings.Repeat("a", 295) + "/taro.yamada@example.com": "/" + strings.Repeat("a", 295) + "/",
		"/" + strings.Repeat("a/", 999) + "taro.yamada@example.com": "/" + strings.Repeat("a/", 149) + "a",
		"/" + strings.Repeat("a", 2100):                             "/",
		"/" + strings.Repeat("a", 400):                              "/" + strings.Repeat("a", maxRequestPath-1),
	} {
		if got := RequestPath(in); got != want {
			t.Errorf("RequestPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// patternsOf は、1つのログを指定し、行を足して、送る型を返す。
func patternsOf(t *testing.T, software, kind string, lines ...string) string {
	t.Helper()
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "test.log")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{{Path: path, Software: software, Kind: kind, Format: "combined"}})
	for _, line := range lines {
		appendLog(t, path, line+"\n")
	}
	*now = now.Add(time.Minute)
	m := c.Collect(t.Context())
	data := mustJSON(t, m.Logs[0].Patterns)
	if kind == LogKindAccess {
		data = mustJSON(t, m.Logs[0].TopRequests)
	}

	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(data)
}

// 前置き（日時・プロセスの番号）を除き、重大度を読む
func TestPatternsBySoftware(t *testing.T) {
	for _, tt := range []struct {
		software, kind string
		lines          []string
		want           string
	}{
		{"apache", "error", []string{
			"[Sun Dec 07 10:00:00.123456 2026] [proxy_fcgi:error] [pid 1234:tid 5678] (70007)The timeout specified has expired: [client 192.0.2.1:5678] AH01075: Error dispatching request to : (polling), referer: https://example.com/?p=1",
			"[Sun Dec 07 10:00:01.123456 2026] [proxy_fcgi:error] [pid 99:tid 1] (70007)The timeout specified has expired: [client 198.51.100.7:1] AH01075: Error dispatching request to : (polling), referer: https://example.com/x",
		}, `[{"template":"(<n>)The timeout specified has expired: [client <ip>] AH01075: Error dispatching request to : (polling), referer: <url>","level":"error","count":2}]`},
		{"php", "error", []string{
			"[07-Dec-2026 10:00:00 Asia/Tokyo] PHP Fatal error:  Uncaught Error: Call to undefined function x() in /var/www/a.php:3",
			"Stack trace:",
			"[07-Dec-2026 10:00:01 UTC] PHP Deprecated:  x",
		}, `[{"template":"Stack trace:","level":null,"count":1},{"template":"PHP Deprecated: x","level":"deprecated","count":1},{"template":"PHP Fatal error: Uncaught Error: Call to undefined function x() in /var/www/a.php:<n>","level":"fatal","count":1}]`},
		{"php-fpm", "error", []string{
			"[07-Dec-2026 10:00:00] WARNING: [pool www] server reached pm.max_children setting (5), consider raising it",
			"[07-Dec-2026 10:00:09] WARNING: [pool www] server reached pm.max_children setting (5), consider raising it",
		}, `[{"template":"[pool www] server reached pm.max_children setting (<n>), consider raising it","level":"warning","count":2}]`},
		{"php-fpm", "slow", []string{
			"[07-Dec-2026 10:00:00]  [pool www] pid 1234",
			"script_filename = /var/www/index.php",
			"[0x00007f3a2b4c5d60] curl_exec() /var/www/wp-includes/Requests.php:42",
		}, `[{"template":"[pool www] pid <n>","level":null,"count":1},{"template":"curl_exec() /var/www/wp-includes/Requests.php:<n>","level":null,"count":1},{"template":"script_filename = /var/www/index.php","level":null,"count":1}]`},
		{"mariadb", "error", []string{
			"2026-12-07 10:00:02 5 [Warning] Aborted connection 5 to db: 'x' user: 'y' host: 'localhost' (Got an error reading communication packets)",
			"2026-12-07T10:00:03.123456Z 0 [ERROR] [MY-010119] [Server] Aborting",
		}, `[{"template":"[MY-010119] [Server] Aborting","level":"error","count":1},{"template":"Aborted connection <n> to db: <str> user: <str> host: <str> (Got an error reading communication packets)","level":"warning","count":1}]`},
		{"mariadb", "slow", []string{
			"# Time: 261207 10:00:00",
			"# User@Host: app[app] @ localhost []",
			"# Query_time: 3.0  Lock_time: 0.0  Rows_sent: 1  Rows_examined: 100000",
			"use wordpress;",
			"SET timestamp=1765000000;",
			"SELECT option_value FROM wp_options WHERE option_name = 'siteurl' LIMIT 1;",
		}, `[{"template":"SELECT option_value FROM wp_options WHERE option_name = <str> LIMIT <n>;","level":null,"count":1}]`},
		{"system", "auth", []string{
			"Dec  7 10:00:00 web sshd[1]: Invalid user oracle from 192.0.2.1 port 50001",
			"2026-12-07T10:00:03+0900 web sshd[2]: Invalid user test from 192.0.2.9 port 50002",
		}, `[{"template":"sshd[<n>]: Invalid user <user> from <ip> port <n>","level":null,"count":2}]`},
		{"nginx", "access", []string{
			`192.0.2.1 - - [07/Dec/2026:10:00:00 +0900] "GET /wp-login.php?x=1 HTTP/1.1" 200 1 "-" "Mozilla/5.0"`,
			`192.0.2.2 - - [07/Dec/2026:10:00:01 +0900] "POST /wp-login.php HTTP/1.1" 302 1 "-" "curl"`,
			`192.0.2.3 - - [07/Dec/2026:10:00:02 +0900] "GET /wp-login.php HTTP/2.0" 200 1 "-" "x"`,
			`192.0.2.4 - - [07/Dec/2026:10:00:03 +0900] "\x16\x03\x01" 400 1 "-" "-"`,
			`192.0.2.5 - - [07/Dec/2026:10:00:04 +0900] "GET /ws HTTP/1.1" 101 1 "-" "-"`,
		}, `[{"method":"GET","path":"/wp-login.php","status_class":"2xx","count":2},{"method":"-","path":"-","status_class":"4xx","count":1},{"method":"POST","path":"/wp-login.php","status_class":"3xx","count":1}]`},
	} {
		if got := patternsOf(t, tt.software, tt.kind, tt.lines...); got != tt.want {
			t.Errorf("%s %s\n got  %s\n want %s", tt.software, tt.kind, got, tt.want)
		}
	}
}

// 送るのは多いものから20件（同じ件数なら、重大度・型の順）。種類が上限を超えたら、1回だけのものを捨てて空ける
func TestPatternsLimit(t *testing.T) {
	var lines []string
	for range 3 {
		lines = append(lines, "2026/12/07 10:00:00 [error] 1#1: common")
	}
	for i := range maxPatternKeys + 30 {
		lines = append(lines, fmt.Sprintf("2026/12/07 10:00:00 [error] 1#1: unique%c%c", 'a'+i%26, 'a'+i/26))
	}
	lines = append(lines, "2026/12/07 10:00:00 [error] 1#1: late", "2026/12/07 10:00:00 [error] 1#1: late")
	got := patternsOf(t, "nginx", "error", lines...)
	if !strings.HasPrefix(got, `[{"template":"common","level":"error","count":3},{"template":"late","level":"error","count":2},{"template":"unique`) ||
		strings.Count(got, `"template"`) != maxPatterns {
		t.Fatalf("got %s", got)
	}

	c := counter{}
	for i := range maxPatternKeys {
		c.add(fmt.Sprint(i))
	}
	c.add("0")
	c.add("new")
	if len(c) != 2 || c["0"] != 2 || c["new"] != 1 {
		t.Fatalf("got %d %v", len(c), c["0"])
	}
}

func BenchmarkTemplate(b *testing.B) {
	line := `upstream timed out (110: Connection timed out) while reading response header from upstream, client: 192.0.2.1, server: example.com, request: "GET /wp-admin/admin-ajax.php?action=x HTTP/1.1", upstream: "fastcgi://unix:/run/php-fpm/www.sock:", host: "example.com"`
	for b.Loop() {
		Template(line, false, true, false)
	}
}

func BenchmarkCountRequest(b *testing.B) {
	l := &logFile{kind: LogKindAccess, budget: time.Hour}
	line := []byte(`192.0.2.1 - - [07/Dec/2026:10:00:00 +0900] "GET /2026/12/07/hello-world/?utm=1 HTTP/1.1" 200 1234 "https://example.com/" "Mozilla/5.0"`)
	for b.Loop() {
		l.countLine(line)
	}
}

// ログがあふれたときは、1回の集計で型にする行の数を限る（件数はすべて数える）
func TestPatternsTemplateLimit(t *testing.T) {
	setTemplateBudget(t, time.Hour, time.Hour, 0)
	lines := make([]string, maxTemplateLines+5)
	for i := range lines {
		lines[i] = "2026/12/07 10:00:00 [error] 1#1: x"
	}
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "error.log")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{{Path: path, Software: "nginx", Kind: "error"}})
	appendLog(t, path, strings.Join(lines, "\n")+"\n")
	*now = now.Add(time.Minute)
	l := c.Collect(t.Context()).Logs[0]
	if l.Counts.(ErrorCounts).Error != uint64(len(lines)) || (*l.Patterns)[0].Count != maxTemplateLines {
		t.Fatalf("got %+v %+v", l.Counts, *l.Patterns)
	}

	// 次の集計では、また型にする
	appendLog(t, path, "2026/12/07 10:00:00 [error] 1#1: x\n")
	if l := c.Collect(t.Context()).Logs[0]; (*l.Patterns)[0].Count != maxTemplateLines+1 {
		t.Fatalf("got %+v", *l.Patterns)
	}
}

func setTemplateBudget(t *testing.T, each, total, least time.Duration) {
	t.Helper()
	oldEach, oldTotal, oldLeast := templateBudget, totalTemplateBudget, minTemplateBudget
	templateBudget, totalTemplateBudget, minTemplateBudget = each, total, least
	t.Cleanup(func() { templateBudget, totalTemplateBudget, minTemplateBudget = oldEach, oldTotal, oldLeast })
}

func TestPatternsTimeLimit(t *testing.T) {
	const lines, files = 3000, 4
	line := "2026/12/07 10:00:00 [error] 1#1: " + strings.Repeat(`open() "/a/b" `, 100) + "\n"
	for name, budget := range map[string][2]time.Duration{
		"1つのログ":  {20 * time.Millisecond, time.Hour},
		"すべてのログ": {time.Hour, 20 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			setTemplateBudget(t, budget[0], budget[1], 0)
			c, dir, now := setupLogs(t)
			var specs []LogSpec
			for i := range files {
				specs = append(specs, LogSpec{Path: filepath.Join(dir, fmt.Sprint(i)), Software: "nginx", Kind: "error"})
				appendLog(t, specs[i].Path, "")
			}
			c.SetLogs(specs)
			for _, spec := range specs {
				appendLog(t, spec.Path, strings.Repeat(line, lines))
			}
			*now = now.Add(time.Minute)
			untouched := 0
			for _, l := range c.Collect(t.Context()).Logs {
				if l.Counts.(ErrorCounts).Error != lines {
					t.Fatalf("件数 %+v", l.Counts)
				}
				if len(*l.Patterns) == 0 {
					untouched++
				} else if got := (*l.Patterns)[0].Count; got >= lines {
					t.Fatalf("すべての行を型にした: %d", got)
				}
			}
			if want := map[bool]int{true: files - 1}[budget[0] > budget[1]]; untouched != want {
				t.Fatalf("型にしなかったログ %d（期待 %d）", untouched, want)
			}
		})
	}
}

func TestPatternsLeastBudget(t *testing.T) {
	setTemplateBudget(t, time.Hour, 0, time.Hour)
	c, dir, now := setupLogs(t)
	var specs []LogSpec
	for i := range 3 {
		specs = append(specs, LogSpec{Path: filepath.Join(dir, fmt.Sprint(i)), Software: "nginx", Kind: "error"})
		appendLog(t, specs[i].Path, "")
	}
	c.SetLogs(specs)
	for _, spec := range specs {
		appendLog(t, spec.Path, "2026/12/07 10:00:00 [error] 1#1: x\n")
	}
	*now = now.Add(time.Minute)
	for _, l := range c.Collect(t.Context()).Logs {
		if len(*l.Patterns) != 1 {
			t.Fatalf("型にしなかった: %+v", l)
		}
	}
}

func TestRequestsTimeLimit(t *testing.T) {
	const lines = 2000
	setTemplateBudget(t, 10*time.Millisecond, time.Hour, 0)
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "access.log")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{{Path: path, Software: "nginx", Kind: "access", Format: "combined"}})
	appendLog(t, path, strings.Repeat(`192.0.2.1 - - [07/Dec/2026:10:00:00 +0900] "GET `+strings.Repeat("/a1b2", 400)+` HTTP/1.1" 502 1 "-" "curl"`+"\n", lines))
	*now = now.Add(time.Minute)
	l := c.Collect(t.Context()).Logs[0]
	if l.Counts != (AccessCounts{Total: lines, Status5xx: lines}) {
		t.Fatalf("件数 %+v", l.Counts)
	}
	if got := (*l.TopRequests)[0].Count; got == 0 || got >= lines {
		t.Fatalf("リクエスト %d", got)
	}
	if got := (*l.TopClients)[0].Count; got != lines {
		t.Fatalf("接続元 %d", got)
	}
}

func TestPatternsSkipQuotesOverBudget(t *testing.T) {
	line := []byte("[07-Dec-2026 10:00:00 UTC] PHP Warning:  " + strings.Repeat("a'", 1000))
	l := &logFile{software: "php", kind: LogKindError, budget: 1}
	l.countPattern(line)
	if l.budget > 0 || l.templated != 1 {
		t.Fatalf("時間を数えていない: %v %d", l.budget, l.templated)
	}
	l.quote = 0
	l.countPattern(line)
	if l.quote != lostQuote || l.templated != 1 {
		t.Fatalf("上限の後も、行を読んだ: %q %d", l.quote, l.templated)
	}
}

func TestCounterKeepsRotatingGrowth(t *testing.T) {
	for _, n := range []struct{ old, late int }{{480, 25}, {450, 60}, {400, 120}} {
		c := counter{}
		for i := range n.old {
			c.add(fmt.Sprint(i))
			c.add(fmt.Sprint(i))
		}
		for range 1000 {
			for i := range n.late {
				c.add(fmt.Sprint("late", i))
			}
		}
		for i := range n.late {
			if got := c[fmt.Sprint("late", i)]; got < 990 {
				t.Fatalf("%+v: late%d = %d", n, i, got)
			}
		}
	}
}

func TestCounterKeepsLateGrowth(t *testing.T) {
	c := counter{}
	for i := range maxPatternKeys {
		c.add(fmt.Sprint(i))
		c.add(fmt.Sprint(i))
	}
	for range 1000 {
		c.add("late")
	}
	if got := c.top(1)[0]; got != "late" || c[got] != 1000 || len(c) > maxPatternKeys {
		t.Fatalf("got %s %d %d", got, c[got], len(c))
	}
}
