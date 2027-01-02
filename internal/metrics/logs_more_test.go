package metrics

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

// collectOne は、1つのログを指定し、行を足して、送る件数を返す。
func collectOne(t *testing.T, software, kind string, lines ...string) any {
	t.Helper()
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "test.log")
	appendLog(t, path, "指定する前の行 PHP Fatal error [ERROR] I/O error\n")
	c.SetLogs([]LogSpec{{Path: path, Software: software, Kind: kind}})
	for _, line := range lines {
		appendLog(t, path, line+"\n")
	}
	*now = now.Add(time.Minute)
	m := c.Collect(t.Context())
	if len(m.Logs) != 1 || !m.Logs[0].Readable {
		t.Fatalf("got %+v", m.Logs)
	}

	return m.Logs[0].Counts
}

func TestCountPHP(t *testing.T) {
	got := collectOne(t, "php", "error",
		"[07-Dec-2026 10:00:00 Asia/Tokyo] PHP Fatal error:  Uncaught Error: Call to undefined function x() in /var/www/a.php:3",
		"Stack trace:",
		"#0 {main}",
		"[07-Dec-2026 10:00:01 Asia/Tokyo] PHP Fatal error:  Allowed memory size of 134217728 bytes exhausted",
		"[07-Dec-2026 10:00:02 UTC] PHP Parse error:  syntax error, unexpected '}' in /var/www/b.php on line 9",
		"[07-Dec-2026 10:00:03 UTC] PHP Warning:  Undefined variable $x in /var/www/c.php on line 2",
		"[07-Dec-2026 10:00:04 UTC] PHP Notice:  x",
		"[07-Dec-2026 10:00:05 UTC] PHP Deprecated:  x")
	if got != (PHPErrorCounts{Fatal: 2, Parse: 1, Warning: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountFPM(t *testing.T) {
	got := collectOne(t, "php-fpm", "error",
		"[07-Dec-2026 10:00:00] WARNING: [pool www] server reached pm.max_children setting (5), consider raising it",
		"[07-Dec-2026 10:00:01] WARNING: [pool www] child 123 exited on signal 9 (SIGKILL) after 10.0 seconds from start",
		"[07-Dec-2026 10:00:02] ERROR: unable to bind listening socket for address '/run/php-fpm/www.sock': Address already in use (98)",
		"[07-Dec-2026 10:00:03.123456] ALERT: oops",
		"[07-Dec-2026 10:00:04] NOTICE: fpm is running, pid 1",
		"[07-Dec-2026 10:00:05] NOTICE: [pool www] max_children を含む NOTICE は数えない")
	if got != (FPMErrorCounts{MaxChildren: 1, Error: 2, Warning: 2}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountFPMSlow(t *testing.T) {
	got := collectOne(t, "php-fpm", "slow",
		"",
		"[07-Dec-2026 10:00:00]  [pool www] pid 1234",
		"script_filename = /var/www/index.php",
		"[0x00007f] sleep() /var/www/index.php:3",
		"",
		"[07-Dec-2026 10:00:10]  [pool api] pid 1235",
		"script_filename = /var/www/api.php")
	if got != (FPMSlowCounts{SlowRequests: 2}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountMariaDB(t *testing.T) {
	got := collectOne(t, "mariadb", "error",
		"2026-12-07 10:00:00 0 [ERROR] InnoDB: Database page corruption on disk or a failed file read of tablespace db/t page [page id: space=5, page number=3]",
		"2026-12-07 10:00:01 0 [Note] InnoDB: Starting crash recovery from checkpoint LSN=123",
		"2026-12-07 10:00:02 5 [Warning] Aborted connection 5 to db: 'x' user: 'y' host: 'localhost' (Too many connections)",
		"2026-12-07T10:00:03.123456Z 0 [ERROR] [MY-010119] [Server] Aborting",
		"2026-12-07 10:00:04 0 [Note] mariadbd: ready for connections.")
	if got != (MariaDBErrorCounts{Error: 2, TooManyConnections: 1, InnoDBCorruption: 1, CrashRecovery: 1}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountMariaDBSlow(t *testing.T) {
	got := collectOne(t, "mariadb", "slow",
		"# Time: 261207 10:00:00",
		"# User@Host: app[app] @ localhost []",
		"# Query_time: 3.0  Lock_time: 0.0  Rows_sent: 1  Rows_examined: 100000",
		"SELECT * FROM t WHERE x = '# User@Host: は先頭でないので数えない';",
		"# User@Host: app[app] @ localhost []",
		"SELECT 1;")
	if got != (MariaDBSlowCounts{SlowQueries: 2}) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountSystem(t *testing.T) {
	got := collectOne(t, "system", "system",
		"Dec  7 10:00:00 web kernel: blk_update_request: I/O error, dev nvme0n1, sector 1234 op 0x0:(READ)",
		"Dec  7 10:00:01 web kernel: EXT4-fs error (device nvme0n1p1): ext4_find_entry:1455: inode #2: comm ls: reading directory lblock 0",
		"Dec  7 10:00:02 web kernel: XFS (nvme1n1): Corruption detected. Unmount and run xfs_repair",
		"Dec  7 10:00:03 web kernel: Out of memory: Killed process 1234 (php-fpm) total-vm:1000kB",
		"Dec  7 10:00:04 web kernel: php-fpm[1234]: segfault at 0 ip 00007f sp 00007f error 4 in libc.so.6",
		"Dec  7 10:00:05 web systemd[1]: nginx.service: Failed with result 'exit-code'.",
		"Dec  7 10:00:06 web systemd[1]: Started Session 1 of User x.")
	if got != (SystemCounts{IOError: 1, FSError: 2, OOM: 1, Segfault: 1, UnitFailed: 1}) {
		t.Fatalf("got %+v", got)
	}
}

// SSH の失敗は、同じ試行を重ねて数えない。IPアドレスごとの最大の件数だけを送り、送信に成功したら数え直す
func TestCountAuth(t *testing.T) {
	c, dir, now := setupLogs(t)
	path := filepath.Join(dir, "secure")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{{Path: path, Software: "system", Kind: "auth"}})
	appendLog(t, path,
		"Dec  7 10:00:00 web sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2\n",
		"Dec  7 10:00:01 web sshd[1]: Failed password for root from 192.0.2.1 port 50000 ssh2\n",
		// 存在しないユーザーは、Invalid user の1行だけを数える
		"Dec  7 10:00:02 web sshd[2]: Invalid user admin from 192.0.2.1 port 50001\n",
		"Dec  7 10:00:02 web sshd[2]: Failed password for invalid user admin from 192.0.2.1 port 50001 ssh2\n",
		"2026-12-07T10:00:03+09:00 web sshd-session[3]: Connection closed by authenticating user root 2001:db8::1 port 50002 [preauth]\n",
		"Dec  7 10:00:04 web sshd[4]: Accepted publickey for ec2-user from 198.51.100.1 port 50003 ssh2\n",
		"Dec  7 10:00:05 web sudo[5]:     bob : 3 incorrect password attempts ; TTY=pts/0 ; PWD=/home/bob ; USER=root ; COMMAND=/bin/ls\n",
		"Dec  7 10:00:06 web sudo[6]:     eve : user NOT in sudoers ; TTY=pts/0 ; PWD=/home/eve ; USER=root ; COMMAND=/bin/ls\n")
	*now = now.Add(time.Minute)
	m := c.Collect(t.Context())
	if got := m.Logs[0].Counts; got != (AuthCounts{SSHFailed: 4, SSHFailedMaxPerIP: 3, SudoFailed: 2}) {
		t.Fatalf("got %+v", got)
	}
	if data := mustJSON(t, m.Logs[0]); strings.Contains(data, "192.0.2.1") {
		t.Fatalf("IPアドレスを送らない: %s", data)
	}

	c.Commit()
	appendLog(t, path, "Dec  7 10:01:00 web sshd[7]: Failed password for root from 203.0.113.9 port 1 ssh2\n")
	if got := c.Collect(t.Context()).Logs[0].Counts; got != (AuthCounts{SSHFailed: 1, SSHFailedMaxPerIP: 1}) {
		t.Fatalf("got %+v", got)
	}
}

// 知らないソフトウェア・種類の組み合わせは数えない
func TestLogsUnknownKinds(t *testing.T) {
	c, dir, _ := setupLogs(t)
	path := filepath.Join(dir, "x.log")
	appendLog(t, path, "")
	c.SetLogs([]LogSpec{
		{Path: path, Software: "php", Kind: "slow"},
		{Path: path, Software: "redis", Kind: "error"},
		{Path: path, Software: "nginx", Kind: "auth"},
	})
	if c.logs != nil && len(c.logs.files) != 0 {
		t.Fatalf("got %d", len(c.logs.files))
	}
}

// journald: カーソルを覚えて続きから読む。system と auth は、同じ path（journald）で別に数える
func TestJournal(t *testing.T) {
	base := "journalctl --no-pager -q --show-cursor "
	system := " _TRANSPORT=kernel + _PID=1"
	auth := " SYSLOG_FACILITY=4 SYSLOG_FACILITY=10"
	c, write := testCollector(t, map[string]string{
		base + "-n 1 -o cat" + system: "前の記録\n-- cursor: s1\n",
		base + "-n 1 -o cat" + auth:   "-- cursor: a1\n",
		base + "-o short-iso --after-cursor=s1" + system: "2026-12-07T10:00:00+0900 web kernel: Out of memory: Killed process 1 (x)\n" +
			"2026-12-07T10:00:01+0900 web systemd[1]: php-fpm.service: Failed with result 'signal'.\n-- cursor: s2\n",
		base + "-o short-iso --after-cursor=a1" + auth:   "2026-12-07T10:00:00+0900 web sshd[1]: Failed password for root from 192.0.2.1 port 1 ssh2\n-- cursor: a2\n",
		base + "-o short-iso --after-cursor=s2" + system: "-- cursor: s2\n",
	})
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }

	// 記録のファイルが無ければ not_found
	c.SetLogs([]LogSpec{{Path: "journald", Software: "system", Kind: "system"}})
	if m := c.Collect(t.Context()); m.Logs[0].Readable || *m.Logs[0].Error != "not_found:journald" {
		t.Fatalf("got %+v", m.Logs)
	}

	write("var/log/journal/0123/system.journal", "")
	c.SetLogs([]LogSpec{})
	c.SetLogs([]LogSpec{{Path: "journald", Software: "system", Kind: "system"}, {Path: "journald", Software: "system", Kind: "auth"}})
	now = now.Add(time.Minute)
	m := c.Collect(t.Context())
	if len(m.Logs) != 2 || m.Logs[0].Kind != "auth" || m.Logs[1].Kind != "system" {
		t.Fatalf("got %+v", m.Logs)
	}
	if got := m.Logs[0].Counts; got != (AuthCounts{SSHFailed: 1, SSHFailedMaxPerIP: 1}) || !m.Logs[0].Readable {
		t.Fatalf("auth: %+v", m.Logs[0])
	}
	if got := m.Logs[1].Counts; got != (SystemCounts{OOM: 1, UnitFailed: 1}) {
		t.Fatalf("system: %+v", got)
	}

	// 続きから読む（同じ記録を数え直さない）
	c.Commit()
	m = c.Collect(t.Context())
	if got := m.Logs[1].Counts; got != (SystemCounts{}) || !m.Logs[1].Readable {
		t.Fatalf("system: %+v", m.Logs[1])
	}
}

// journald の記録を開けなければ permission_denied:journald
func TestJournalPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root は権限に関係なく読めるため")
	}
	c, write := testCollector(t, nil)
	write("var/log/journal/0123/system.journal", "")
	os.Chmod(filepath.Join(c.Root, "var/log/journal/0123"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(c.Root, "var/log/journal/0123"), 0o755) })
	c.SetLogs([]LogSpec{{Path: "journald", Software: "system", Kind: "auth"}})
	if m := c.Collect(t.Context()); m.Logs[0].Readable || *m.Logs[0].Error != "permission_denied:journald" {
		t.Fatalf("got %+v", m.Logs)
	}
}

// 送る JSON の形（ソフトウェアと種類ごとの counts）
func TestLogCountsJSON(t *testing.T) {
	cases := map[string]any{
		`{"fatal":0,"parse":0,"warning":0}`:        PHPErrorCounts{},
		`{"max_children":0,"error":0,"warning":0}`: FPMErrorCounts{},
		`{"slow_requests":0}`:                      FPMSlowCounts{},
		`{"error":0,"too_many_connections":0,"innodb_corruption":0,"crash_recovery":0}`: MariaDBErrorCounts{},
		`{"slow_queries":0}`: MariaDBSlowCounts{},
		`{"io_error":0,"fs_error":0,"oom":0,"segfault":0,"unit_failed":0}`: SystemCounts{},
		`{"ssh_failed":0,"ssh_failed_max_per_ip":0,"sudo_failed":0}`:       AuthCounts{},
	}
	for want, v := range cases {
		if got := mustJSON(t, v); got != want {
			t.Errorf("got %s want %s", got, want)
		}
	}
}

func TestCountAuthRepeated(t *testing.T) {
	got := collectOne(t, "system", "auth",
		"Dec  7 10:00:00 web sshd[1]: Failed password for root from 192.0.2.1 port 1 ssh2",
		"Dec  7 10:00:09 web sshd[1]: message repeated 5 times: [ Failed password for root from 192.0.2.1 port 1 ssh2]",
		"Dec  7 10:00:10 web sshd[1]: message repeated 999999999 times: [ Failed password for root from 192.0.2.2 port 1 ssh2]",
		"Dec  7 10:00:11 web sshd[1]: Invalid user x]: message repeated 7 times: [ from 192.0.2.3 port 1",
		"Dec  7 10:00:12 web sshd[1] message repeated 3 times: [Failed password for root from 192.0.2.4 port 1 ssh2]")
	if got != (AuthCounts{SSHFailed: 6 + maxRepeated + 1 + 3, SSHFailedMaxPerIP: maxRepeated}) {
		t.Fatalf("got %+v", got)
	}
}

func TestJournalTimeout(t *testing.T) {
	c, write := testCollector(t, nil)
	write("var/log/journal/0123/system.journal", "")
	var calls []string
	timeout := false
	c.Run = func(_ context.Context, _ command.Options, _ string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if timeout {
			return []byte("2026-12-07T10:00:00+0900 web kernel: x\n"), context.DeadlineExceeded
		}
		return []byte("-- cursor: s1\n"), nil
	}
	c.SetLogs([]LogSpec{{Path: "journald", Software: "system", Kind: "system"}})
	timeout = true
	if m := c.Collect(t.Context()); m.Logs[0].Readable || *m.Logs[0].Error != "read_error:journald" {
		t.Fatalf("got %+v", m.Logs)
	}
	timeout = false
	if m := c.Collect(t.Context()); !m.Logs[0].Readable {
		t.Fatalf("got %+v", m.Logs)
	}
	c.Collect(t.Context())
	if got := strings.Join(calls[len(calls)-3:], "\n"); strings.Count(got, "--after-cursor=s1") != 2 || strings.Count(got, "--since=@") != 1 {
		t.Fatalf("got %s", got)
	}
}
