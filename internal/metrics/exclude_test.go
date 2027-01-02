package metrics

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const webproxiedUA = "WebProxied-SiteVerification/1.0 (+https://webproxied.com/about/access)"

func accessLine(ip, path string, status int, ua string) string {
	return ip + ` - - [15/Dec/2026:10:00:00 +0900] "GET ` + path + ` HTTP/1.1" ` + strconv.Itoa(status) + ` 10 "-" "` + ua + `"` + "\n"
}

func TestUserAgent(t *testing.T) {
	cases := []struct {
		line, want string
		ok         bool
	}{
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10 "-" "curl/8.0"`, "curl/8.0", true},
		// 引用符の中のエスケープ（apache の \"）と、User-Agent の後のフィールド（nginx の $http_x_forwarded_for など）
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET /\"a HTTP/1.1" 200 - "https://x/\"y" "Mozilla \"q\"" "198.51.100.8"`, `Mozilla \"q\"`, true},
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10 "-" ""`, "", true},
		// common（User-Agent を記録しない）
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10`, "", false},
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10 "-"`, "", false},
		{`192.0.2.4 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10 "-" "unterminated`, "", false},
		{`garbage`, "", false},
	}
	for _, c := range cases {
		got, ok := userAgent([]byte(c.line))
		if ok != c.ok || string(got) != c.want {
			t.Errorf("%s:\n got %q %v\nwant %q %v", c.line, got, ok, c.want, c.ok)
		}
	}
}

func TestSetLogExclude(t *testing.T) {
	c := &Collector{}
	// 空・長すぎる User-Agent、IPでない値・ゾーン付きのアドレスは捨てる
	c.SetLogExclude(
		[]string{"", "  ", strings.Repeat("あ", 256), "WebProxied", strings.Repeat("あ", 255)},
		[]string{"198.51.100.77", "203.0.113.9/24", "2001:db8::/32", "::ffff:198.51.100.0/120", "fe80::1%eth0", "x", "192.0.2.4/33", ""},
	)
	if got := len(c.exclude.userAgents); got != 2 || c.exclude.userAgents[0] != "webproxied" {
		t.Fatalf("user_agents: %q", c.exclude.userAgents)
	}
	var prefixes []string
	for _, p := range c.exclude.prefixes {
		prefixes = append(prefixes, p.String())
	}
	if got := strings.Join(prefixes, " "); got != "198.51.100.77/32 203.0.113.0/24 2001:db8::/32 198.51.100.0/24" {
		t.Fatalf("ips: %s", got)
	}

	// 上限を超えた分は使わない
	many := make([]string, 60)
	for i := range many {
		many[i] = "10.0.0." + strconv.Itoa(i)
	}
	c.SetLogExclude(many, many)
	if len(c.exclude.userAgents) != MaxExcludeUserAgents || len(c.exclude.prefixes) != MaxExcludeIPs {
		t.Fatalf("上限: %d %d", len(c.exclude.userAgents), len(c.exclude.prefixes))
	}

	// ips が空なら、何も除かない
	for _, args := range [][2][]string{{{"WebProxied"}, {}}, {{""}, {"x"}}, {{}, {}}} {
		c.SetLogExclude(args[0], args[1])
		if c.exclude != nil {
			t.Fatalf("除かない: %+v", args)
		}
	}

	// user_agents が空なら、アクセスログは除かず、エラーログは ips だけで除く
	c.SetLogExclude([]string{}, []string{"198.51.100.77"})
	if c.exclude.match([]byte(accessLine("198.51.100.77", "/", 200, webproxiedUA))) {
		t.Fatal("user_agents が空なら、アクセスログは除かない")
	}
	if !c.exclude.matchError([]byte(`2026/12/17 07:00:00 [error] 1#1: *1 access forbidden by rule, client: 198.51.100.77, server: x, request: "GET //.env HTTP/1.1", host: "x"`)) {
		t.Fatal("エラーログは ips だけで除く")
	}
}

func TestLogExcludeMatchError(t *testing.T) {
	c := &Collector{}
	c.SetLogExclude([]string{"webproxied"}, []string{"203.0.113.77", "2001:db8::/32"})
	cases := []struct {
		line string
		want bool
	}{
		// nginx
		{`2026/12/17 07:00:00 [error] 1234#1234: *5 access forbidden by rule, client: 203.0.113.77, server: example.com, request: "GET //.env HTTP/1.1", host: "example.com"`, true},
		{`2026/12/17 07:00:00 [error] 1#1: *6 open() "/var/www/html/.git/HEAD" failed (2: No such file or directory), client: 2001:db8::5, server: x, request: "GET /.git/HEAD HTTP/1.1"`, true},
		{`2026/12/17 07:00:00 [error] 1#1: *7 access forbidden by rule, client: 198.51.100.1, server: x, request: "GET //.env HTTP/1.1"`, false},
		// 行の終わりの client
		{`2026/12/17 07:00:00 [info] 1#1: *8 client closed connection while waiting for request, client: 203.0.113.77`, true},
		// Apache（ポートあり・なし・IPv6）
		{`[Wed Dec 17 07:00:00.123456 2026] [authz_core:error] [pid 1:tid 2] [client 203.0.113.77:51234] AH01630: client denied by server configuration: /var/www/html/.env`, true},
		{`[Wed Dec 17 07:00:00 2026] [error] [client 203.0.113.77] File does not exist: /var/www/html/.env`, true},
		{`[Wed Dec 17 07:00:00.123456 2026] [core:error] [pid 1] [client [2001:db8::5]:51234] AH00037: Symbolic link not allowed`, true},
		{`[Wed Dec 17 07:00:00.123456 2026] [core:error] [pid 1] [client 2001:db8::5:51234] AH00037: Symbolic link not allowed`, true},
		{`[Wed Dec 17 07:00:00.123456 2026] [authz_core:error] [pid 1] [client 198.51.100.1:51234] AH01630: client denied`, false},
		// クライアントのIPが読めない行は除かない
		{`2026/12/17 07:00:00 [crit] 1#1: accept4() failed (24: Too many open files)`, false},
		{`2026/12/17 07:00:00 [error] 1#1: *9 x, client: unix:, server: x`, false},
		// 本文に当社のIPを書き込んでも、ほかの client の行は除かない
		{`2026/12/17 07:00:00 [error] 1#1: *10 open() "/var/www/html/, client: 203.0.113.77, x" failed (2: No such file or directory), client: 198.51.100.1, server: x, request: "GET /, client: 203.0.113.77, x HTTP/1.1"`, false},
		{`[Wed Dec 17 07:00:00 2026] [core:error] [pid 1] [client 198.51.100.1:5] File does not exist: /var/www/html/[client 203.0.113.77:1]`, false},
	}
	for _, x := range cases {
		if got := c.exclude.matchError([]byte(x.line)); got != x.want {
			t.Errorf("%s: got %v", x.line, got)
		}
	}
}

// nginx・Apache のエラーログでは、当社のIPの行を、件数にも型にも数えない。ほかのログは今どおり
func TestLogExcludeErrorCounts(t *testing.T) {
	c, dir, now := setupLogs(t)
	nginxError := filepath.Join(dir, "error.log")
	apacheError := filepath.Join(dir, "apache-error.log")
	phpError := filepath.Join(dir, "php-error.log")
	for _, p := range []string{nginxError, apacheError, phpError} {
		appendLog(t, p)
	}
	c.SetLogs([]LogSpec{
		{Path: nginxError, Software: "nginx", Kind: "error"},
		{Path: apacheError, Software: "apache", Kind: "error"},
		{Path: phpError, Software: "php", Kind: "error"},
	})
	c.SetLogExclude([]string{"webproxied"}, []string{"203.0.113.77"})
	appendLog(t, nginxError,
		"2026/12/17 07:00:00 [error] 1#1: *1 access forbidden by rule, client: 203.0.113.77, server: x, request: \"GET //.env HTTP/1.1\", host: \"x\"\n",
		"2026/12/17 07:00:01 [error] 1#1: *2 access forbidden by rule, client: 198.51.100.1, server: x, request: \"GET //.env HTTP/1.1\", host: \"x\"\n",
		"2026/12/17 07:00:02 [crit] 1#1: accept4() failed (24: Too many open files)\n")
	appendLog(t, apacheError,
		"[Wed Dec 17 07:00:00.123456 2026] [authz_core:error] [pid 1:tid 2] [client 203.0.113.77:51234] AH01630: client denied by server configuration: /var/www/html/.env\n",
		"[Wed Dec 17 07:00:01.123456 2026] [authz_core:error] [pid 1:tid 2] [client 198.51.100.1:51234] AH01630: client denied by server configuration: /var/www/html/.env\n")
	appendLog(t, phpError, "[17-Dec-2026 07:00:00 UTC] PHP Warning:  x in /var/www/a.php on line 1, client: 203.0.113.77, y\n")
	*now = now.Add(time.Minute)

	byPath := map[string]Log{}
	for _, l := range c.Collect(t.Context()).Logs {
		byPath[l.Path] = l
	}
	if got := byPath[nginxError].Counts.(ErrorCounts); got.Error != 1 || got.Crit != 1 {
		t.Fatalf("nginx の件数: %+v", got)
	}
	if got := byPath[apacheError].Counts.(ErrorCounts); got.Error != 1 {
		t.Fatalf("Apache の件数: %+v", got)
	}
	// 型の件数の合計も、除いた行を数えない
	for path, want := range map[string]uint64{nginxError: 2, apacheError: 1} {
		total := uint64(0)
		for _, p := range *byPath[path].Patterns {
			total += p.Count
		}
		if total != want {
			t.Fatalf("%s の型: %+v", path, *byPath[path].Patterns)
		}
	}
	if got := byPath[phpError].Counts.(PHPErrorCounts); got.Warning != 1 {
		t.Fatalf("PHP は今どおり: %+v", got)
	}
}

func TestLogExcludeMatch(t *testing.T) {
	c := &Collector{}
	c.SetLogExclude([]string{"webproxied-siteverification"}, []string{"198.51.100.77", "203.0.113.0/24", "2001:db8::/32"})
	cases := []struct {
		line string
		want bool
	}{
		{accessLine("198.51.100.77", "/", 200, webproxiedUA), true},
		{accessLine("203.0.113.200", "/", 200, webproxiedUA), true},
		{accessLine("2001:db8::5", "/", 200, webproxiedUA), true},
		// IPv4 を IPv6 の形で記録したアドレス
		{accessLine("::ffff:198.51.100.77", "/", 200, webproxiedUA), true},
		// IPだけ・User-Agent だけでは除かない
		{accessLine("198.51.100.77", "/", 200, "curl/8.0"), false},
		{accessLine("198.51.100.1", "/", 200, webproxiedUA), false},
		// common（User-Agent を記録しない）では除かない
		{`198.51.100.77 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10`, false},
		// 先頭がIPでない（ホスト名を記録する設定）なら除かない
		{accessLine("monitor.example", "/", 200, webproxiedUA), false},
	}
	for _, x := range cases {
		if got := c.exclude.match([]byte(x.line)); got != x.want {
			t.Errorf("%s: got %v", x.line, got)
		}
	}

	var none *logExclude
	if none.match([]byte(accessLine("198.51.100.77", "/", 200, webproxiedUA))) {
		t.Fatal("条件が無ければ除かない")
	}
}

// log_format の先頭に、応答の時間などを足した形（nginx の $request_time $upstream_response_time $upstream_cache_status $remote_addr …）
func TestClientIP(t *testing.T) {
	cases := []struct {
		line, want string
	}{
		{`203.0.113.77 - - [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "203.0.113.77"},
		{`0.053 0.051 - 203.0.113.77 - - [15/Dec/2026:06:02:04 +0000] "GET /wp-login.php HTTP/1.1" 200 10 "-" "x"`, "203.0.113.77"},
		// Basic 認証のあるページ（remote_user に名前が入る）
		{`0.053 0.051 HIT 203.0.113.77 - user [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "203.0.113.77"},
		{`0.001 - - 2001:db8::5 - - [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "2001:db8::5"},
		// 先頭が IP アドレスなら、それを使う
		{`192.0.2.1 10.0.0.1 - - [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "192.0.2.1"},
		// IP アドレスでなければ読めない
		{`0.053 0.051 - monitor.example - - [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, ""},
		{`- - [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, ""},
		{`[15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, ""},
		{`0.053 0.051 garbage`, ""},
		{`0.053 0.051 - 192.0.2.9 - 203.0.113.77 - x [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "192.0.2.9"},
		{`0.053 0.051 203.0.113.77 ident user [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "x"`, "203.0.113.77"},
	}
	for _, c := range cases {
		addr, ok := clientIP([]byte(c.line))
		got := ""
		if ok {
			got = addr.String()
		}
		if got != c.want {
			t.Errorf("%s: got %q want %q", c.line, got, c.want)
		}
	}

	// 本番の形の行でも、User-Agent を読み、除く
	c := &Collector{}
	c.SetLogExclude([]string{webproxiedUA}, []string{"203.0.113.77"})
	line := `0.053 0.051 - 203.0.113.77 - user [15/Dec/2026:06:02:04 +0000] "GET /wp-login.php HTTP/1.1" 200 4321 "-" "` + webproxiedUA + `"`
	if ua, ok := userAgent([]byte(line)); !ok || string(ua) != webproxiedUA {
		t.Fatalf("User-Agent: %q %v", ua, ok)
	}
	if !c.exclude.match([]byte(line)) {
		t.Fatal("本番の形の行を除かない")
	}
	for _, prefix := range []string{
		"0.053 203.0.113.77 - 192.0.2.9 - -", "0.053 192.0.2.9 - 203.0.113.77 - x", "203.0.113.77 - 192.0.2.9 - -", "192.0.2.9 - 203.0.113.77 - x",
	} {
		line := prefix + ` [15/Dec/2026:06:02:04 +0000] "GET / HTTP/1.1" 200 10 "-" "` + webproxiedUA + `"`
		if c.exclude.match([]byte(line)) {
			t.Errorf("ほかの送信元を含む行を除いてしまう: %s", line)
		}
	}
}

// 除いた行は、件数（total・5xx）にも、多いリクエストにも数えない。nginx のエラーログは、IP だけで除く
func TestLogExcludeCounts(t *testing.T) {
	c, dir, now := setupLogs(t)
	access := filepath.Join(dir, "access.log")
	errorLog := filepath.Join(dir, "error.log")
	appendLog(t, access)
	appendLog(t, errorLog)
	c.SetLogs([]LogSpec{
		{Path: access, Software: "nginx", Kind: "access", Format: "combined"},
		{Path: errorLog, Software: "nginx", Kind: "error"},
	})
	c.SetLogExclude([]string{"WebProxied-SiteVerification"}, []string{"198.51.100.77"})
	appendLog(t, access,
		accessLine("198.51.100.77", "/probe", 500, webproxiedUA),
		accessLine("198.51.100.77", "/probe", 200, webproxiedUA),
		accessLine("198.51.100.77", "/page", 200, "curl/8.0"),
		accessLine("192.0.2.7", "/page", 503, webproxiedUA))
	appendLog(t, errorLog, "2026/12/15 10:00:00 [error] 1#1: *1 x, client: 198.51.100.77, request: \"GET / HTTP/1.1\", host: \"x\", user_agent: \""+webproxiedUA+"\"\n")
	*now = now.Add(time.Minute)

	m := c.Collect(t.Context())
	byPath := map[string]Log{}
	for _, l := range m.Logs {
		byPath[l.Path] = l
	}
	if got := byPath[access].Counts.(AccessCounts); got != (AccessCounts{Total: 2, Status5xx: 1}) {
		t.Fatalf("件数: %+v", got)
	}
	requests := *byPath[access].TopRequests
	if len(requests) != 2 {
		t.Fatalf("多いリクエスト: %+v", requests)
	}
	for _, r := range requests {
		if r.Path != "/page" {
			t.Fatalf("除いた行を数えた: %+v", requests)
		}
	}
	if got := byPath[errorLog].Counts.(ErrorCounts); got.Error != 0 {
		t.Fatalf("エラーログの当社のIPの行: %+v", got)
	}

	// 条件を空にしたら、除かない
	c.SetLogExclude([]string{}, []string{})
	appendLog(t, access, accessLine("198.51.100.77", "/probe", 200, webproxiedUA))
	*now = now.Add(time.Minute)
	c.Commit()
	m = c.Collect(t.Context())
	for _, l := range m.Logs {
		if l.Path == access && l.Counts.(AccessCounts).Total != 1 {
			t.Fatalf("空の条件: %+v", l.Counts)
		}
	}
}

// 古い access_logs の指定（metrics.access_log）でも除く
func TestLogExcludeLegacy(t *testing.T) {
	c, dir, now := setupLogs(t)
	access := filepath.Join(dir, "access.log")
	appendLog(t, access)
	c.SetAccessLogs([]AccessLogSpec{{Path: access, Format: "combined"}})
	c.SetLogExclude([]string{"webproxied"}, []string{"198.51.100.77"})
	appendLog(t, access, accessLine("198.51.100.77", "/", 502, webproxiedUA), accessLine("10.0.0.1", "/", 502, "curl"))
	*now = now.Add(time.Minute)

	if got := c.Collect(t.Context()).AccessLog; got.Total != 1 || got.Status5xx != 1 {
		t.Fatalf("access_log: %+v", got)
	}
}
