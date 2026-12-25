package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseErrorLine(t *testing.T) {
	cases := []struct {
		line string
		want ErrorLine
	}{
		{`2026/12/07 10:00:00 [error] 1234#1234: *5 upstream timed out (110: Connection timed out) while reading response header from upstream, client: 192.0.2.1`,
			ErrorLine{Level: "error", UpstreamTimeout: true}},
		{`2026/12/07 10:00:00 [error] 1234#1234: *6 connect() to unix:/run/php-fpm/www.sock failed (111: Connection refused) while connecting to upstream, client: 192.0.2.1`,
			ErrorLine{Level: "error", UpstreamFailed: true}},
		{`2026/12/07 10:00:00 [error] 1234#1234: *7 no live upstreams while connecting to upstream`,
			ErrorLine{Level: "error", UpstreamFailed: true}},
		{`2026/12/07 10:00:00 [crit] 1234#1234: accept4() failed (24: Too many open files)`,
			ErrorLine{Level: "crit", TooManyOpenFiles: true}},
		{`2026/12/07 10:00:00 [emerg] 1#1: bind() to 0.0.0.0:80 failed (98: Address already in use)`, ErrorLine{Level: "emerg"}},
		{`2026/12/07 10:00:00 [warn] 1#1: conflicting server name "example.com" on 0.0.0.0:80, ignored`, ErrorLine{Level: "warn"}},
		{`2026/12/07 10:00:00 [notice] 1#1: signal process started`, ErrorLine{Level: "notice"}},
		{`[Sun Dec 07 10:00:00.123456 2026] [proxy_fcgi:error] [pid 1234:tid 5678] (70007)The timeout specified has expired: [client 192.0.2.1:5678] AH01075: Error dispatching request to :`,
			ErrorLine{Level: "error", UpstreamTimeout: true}},
		{`[Sun Dec 07 10:00:00.123456 2026] [proxy:error] [pid 1234:tid 5678] (111)Connection refused: AH00957: FCGI: attempt to connect to 127.0.0.1:9000 (*) failed`,
			ErrorLine{Level: "error", UpstreamFailed: true}},
		{`[Sun Dec 07 10:00:00.123456 2026] [core:alert] [pid 1234] [client 192.0.2.1:5678] /var/www/html/.htaccess: Invalid command 'x'`, ErrorLine{Level: "alert"}},
		{`[Sun Dec 07 10:00:00 2026] [error] [client 192.0.2.1] File does not exist: /var/www/html/favicon.ico`, ErrorLine{Level: "error"}},
		{`[Sun Dec 07 10:00:00.123456 2026] [mpm_event:notice] [pid 1:tid 1] AH00489: Apache/2.4.62 configured -- resuming normal operations`, ErrorLine{Level: "notice"}},
	}
	for _, c := range cases {
		got, ok := ParseErrorLine([]byte(c.line))
		if !ok || got != c.want {
			t.Errorf("%s:\n got %+v %v\nwant %+v", c.line, got, ok, c.want)
		}
	}

	// 重大度の無い行（続きの行・ほかの形式）と、行の先頭から遠い [error] は数えない
	for _, line := range []string{"", "PHP Fatal error:  Uncaught Error in /var/www/x.php:3", "Stack trace: upstream timed out", "#0 {main}", strings.Repeat("x", 80) + " [error] x"} {
		if _, ok := ParseErrorLine([]byte(line)); ok {
			t.Errorf("数えない行を数える: %q", line)
		}
	}
}

// logs の指定: ログごとに、アクセスログは 4xx・5xx、エラーログは重大度とパターンを数え、metrics.logs で送る（access_log は送らない）
func TestLogs(t *testing.T) {
	c, dir, now := setupLogs(t)
	access := filepath.Join(dir, "access.log")
	errorLog := filepath.Join(dir, "error.log")
	appendLog(t, access, logLine(500))
	appendLog(t, errorLog, "2026/12/07 09:00:00 [crit] 1#1: old\n")

	c.SetLogs([]LogSpec{
		{Path: access, Software: "nginx", Kind: "access", Format: "combined"},
		{Path: errorLog, Software: "nginx", Kind: "error"},
		{Path: filepath.Join(dir, "missing.log"), Software: "nginx", Kind: "error"},
		{Path: "/etc/passwd", Software: "nginx", Kind: "error"},
		{Path: filepath.Join(dir, "json.log"), Software: "nginx", Kind: "access", Format: "json"},
		{Path: filepath.Join(dir, "other.log"), Software: "nginx", Kind: "other"},
	})
	appendLog(t, access, logLine(200), logLine(404), logLine(403), logLine(502))
	appendLog(t, errorLog,
		"2026/12/07 10:00:00 [error] 1#1: *1 upstream timed out (110: Connection timed out) while reading response header from upstream\n",
		"2026/12/07 10:00:01 [error] 1#1: *2 connect() failed (111: Connection refused) while connecting to upstream\n",
		"2026/12/07 10:00:02 [crit] 1#1: accept4() failed (24: Too many open files)\n",
		"2026/12/07 10:00:03 [warn] 1#1: x\n",
		"2026/12/07 10:00:04 [notice] 1#1: x\n",
		"続きの行 upstream timed out\n",
		"2026/12/07 10:00:05 [emerg] 1#1: x\n",
		"2026/12/07 10:00:06 [alert] 1#1: x\n")
	*now = now.Add(time.Minute)

	m := c.Collect(t.Context())
	if m.AccessLog != nil {
		t.Fatal("logs の指定では access_log を送らない")
	}
	str := func(s string) *string { return &s }
	start := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	noPatterns, noRequests := &[]Pattern{}, &[]Request{}
	want := []Log{
		{Path: access, Kind: "access", WindowStart: start, WindowSeconds: 60, Readable: true, Counts: AccessCounts{Total: 4, Status4xx: 2, Status5xx: 1},
			TopRequests:   &[]Request{{"GET", "/", "4xx", 2}, {"GET", "/", "2xx", 1}, {"GET", "/", "5xx", 1}},
			TopClients:    &[]Client{{"10.0.0.1", 4, 2, 1, []Request{{"GET", "/", "4xx", 2}, {"GET", "/", "2xx", 1}, {"GET", "/", "5xx", 1}}, []UserAgent{{"test", 4}}}},
			TopUserAgents: &[]UserAgent{{"test", 4}}},
		{Path: errorLog, Kind: "error", WindowStart: start, WindowSeconds: 60, Readable: true,
			Counts: ErrorCounts{Emerg: 1, Alert: 1, Crit: 1, Error: 2, Warn: 1, UpstreamTimeout: 1, UpstreamFailed: 1, TooManyOpenFiles: 1},
			Patterns: &[]Pattern{
				{"x", str("alert"), 1},
				{"accept4() failed (<n>: Too many open files)", str("crit"), 1},
				{"x", str("emerg"), 1},
				{"connect() failed (<n>: Connection refused) while connecting to upstream", str("error"), 1},
				{"upstream timed out (<n>: Connection timed out) while reading response header from upstream", str("error"), 1},
				{"x", str("notice"), 1},
				{"x", str("warn"), 1},
			}},
		{Path: filepath.Join(dir, "json.log"), Kind: "access", WindowStart: start, WindowSeconds: 60, Error: str("unsupported_format:" + filepath.Join(dir, "json.log")), Counts: AccessCounts{}, TopRequests: noRequests, TopClients: &[]Client{}, TopUserAgents: &[]UserAgent{}},
		{Path: filepath.Join(dir, "missing.log"), Kind: "error", WindowStart: start, WindowSeconds: 60, Error: str("not_found:" + filepath.Join(dir, "missing.log")), Counts: ErrorCounts{}, Patterns: noPatterns},
		{Path: "/etc/passwd", Kind: "error", WindowStart: start, WindowSeconds: 60, Error: str("not_allowed:/etc/passwd"), Counts: ErrorCounts{}, Patterns: noPatterns},
	}
	// パスの順（/etc/passwd は先）
	want = append(want[len(want)-1:], want[:len(want)-1]...)
	if data, wantData := mustJSON(t, m.Logs), mustJSON(t, want); data != wantData {
		t.Fatalf("got  %s\nwant %s", data, wantData)
	}

	// 送信に成功したら、数え直す（期間は集計した時刻から）
	c.Commit()
	appendLog(t, errorLog, "2026/12/07 10:01:00 [error] 1#1: x\n")
	*now = now.Add(time.Minute)
	m = c.Collect(t.Context())
	for _, l := range m.Logs {
		if l.Path == errorLog {
			if l.Counts != (ErrorCounts{Error: 1}) || l.WindowSeconds != 60 || !l.WindowStart.Equal(start.Add(time.Minute)) ||
				mustJSON(t, l.Patterns) != `[{"template":"x","level":"error","count":1}]` {
				t.Fatalf("got %+v", l)
			}
		}
	}

	// 失敗したら（Commit しなければ）、次の送信で合わせて送る
	appendLog(t, errorLog, "2026/12/07 10:02:00 [error] 1#1: x\n")
	*now = now.Add(time.Minute)
	for _, l := range c.Collect(t.Context()).Logs {
		if l.Path == errorLog && (l.Counts != (ErrorCounts{Error: 2}) || l.WindowSeconds != 120 ||
			mustJSON(t, l.Patterns) != `[{"template":"x","level":"error","count":2}]`) {
			t.Fatalf("got %+v", l)
		}
	}

	// 空の指定で、数えるのをやめる
	c.SetLogs([]LogSpec{})
	if m := c.Collect(t.Context()); m.Logs != nil || m.AccessLog != nil {
		t.Fatalf("got %+v", m.Logs)
	}
}

// 古い指定（access_logs）では、今までどおり access_log を送り、logs は送らない。同じログの種類が変わったら、数え直す
func TestLogsLegacyAndKindChange(t *testing.T) {
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "access.log")
	appendLog(t, path, "")

	c.SetAccessLogs([]AccessLogSpec{{Path: path, Format: "combined"}})
	appendLog(t, path, logLine(404), logLine(503))
	*now = now.Add(time.Minute)
	m := c.Collect(t.Context())
	if m.Logs != nil || m.AccessLog == nil || m.AccessLog.Total != 2 || m.AccessLog.Status5xx != 1 {
		t.Fatalf("got %+v %+v", m.AccessLog, m.Logs)
	}
	c.Commit()

	// logs の指定に替わったら、metrics.logs で送る
	c.SetLogs([]LogSpec{{Path: path, Software: "apache", Kind: "access", Format: "combined"}})
	appendLog(t, path, logLine(500))
	m = c.Collect(t.Context())
	if m.AccessLog != nil || len(m.Logs) != 1 || m.Logs[0].Counts != (AccessCounts{Total: 1, Status5xx: 1}) {
		t.Fatalf("got %+v %+v", m.AccessLog, m.Logs)
	}
	c.Commit()

	// 種類が変わったら、今の末尾から数え直す
	c.SetLogs([]LogSpec{{Path: path, Software: "apache", Kind: "error"}})
	appendLog(t, path, "[Sun Dec 07 10:00:00.1 2026] [core:error] [pid 1] x\n")
	m = c.Collect(t.Context())
	if len(m.Logs) != 1 || m.Logs[0].Kind != "error" || m.Logs[0].Counts != (ErrorCounts{Error: 1}) {
		t.Fatalf("got %+v", m.Logs)
	}
}

// 読めないログ（権限が無い）
func TestLogsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root は権限に関係なく読めるため")
	}
	c, dir, _ := setupLogs(t)
	path := filepath.Join(dir, "error.log")
	appendLog(t, path, "")
	os.Chmod(path, 0)
	c.SetLogs([]LogSpec{{Path: path, Software: "nginx", Kind: "error"}})
	m := c.Collect(t.Context())
	if len(m.Logs) != 1 || m.Logs[0].Readable || *m.Logs[0].Error != "permission_denied:"+path {
		t.Fatalf("got %+v", m.Logs)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// 送る JSON の形（error は読めたときは null、counts の キー）
func TestLogJSON(t *testing.T) {
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	got := mustJSON(t, Log{Path: "/var/log/nginx/error.log", Kind: "error", WindowStart: start, WindowSeconds: 60, Readable: true, Counts: ErrorCounts{Crit: 1}})
	if want := `{"path":"/var/log/nginx/error.log","kind":"error","window_start":"2026-12-07T10:00:00Z","window_seconds":60,"readable":true,"error":null,"counts":{"emerg":0,"alert":0,"crit":1,"error":0,"warn":0,"upstream_timeout":0,"upstream_failed":0,"too_many_open_files":0}}`; got != want {
		t.Fatalf("got %s", got)
	}
	got = mustJSON(t, AccessCounts{Total: 3, Status4xx: 1, Status5xx: 1})
	if want := `{"total":3,"status_4xx":1,"status_5xx":1}`; got != want {
		t.Fatalf("got %s", got)
	}
}
