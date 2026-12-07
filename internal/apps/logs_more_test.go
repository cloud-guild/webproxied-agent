package apps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// RHEL 系: php-fpm の error_log・slowlog・php_admin_value[error_log]、MariaDB の log-error・相対パスの slow_query_log_file、rsyslog のログ
func TestDiscoverMoreLogsRHEL(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/php.ini"), "[PHP]\n; error_log = php_errors.log\nlog_errors = On\n")
	write(t, filepath.Join(root, "etc/php-fpm.conf"), "[global]\npid = /run/php-fpm/php-fpm.pid\nerror_log = /var/log/php-fpm/error.log\ninclude=/etc/php-fpm.d/*.conf\n")
	write(t, filepath.Join(root, "etc/php-fpm.d/www.conf"), "[www]\nuser = apache\nslowlog = /var/log/php-fpm/www-slow.log\nphp_admin_value[error_log] = /var/log/php-fpm/www-error.log\nphp_admin_flag[log_errors] = on\n")
	write(t, filepath.Join(root, "etc/my.cnf.d/mariadb-server.cnf"), "[mysqld]\ndatadir=/var/lib/mysql\nlog-error=/var/log/mariadb/mariadb.log\nslow_query_log_file = slow.log # 相対パスは datadir から\n")
	for _, f := range []string{"var/log/php-fpm/error.log", "var/log/php-fpm/www-slow.log", "var/log/php-fpm/www-error.log",
		"var/log/mariadb/mariadb.log", "var/log/messages", "var/log/secure", "var/log/messages-20261201"} {
		write(t, filepath.Join(root, f), "")
	}
	os.MkdirAll(filepath.Join(root, "var/log/journal/0123"), 0o755)

	got := discoverLogs(t, root)
	want := []LogCandidate{
		{Software: "mariadb", Kind: "slow", Path: "/var/lib/mysql/slow.log", Error: strp("not_allowed:/var/lib/mysql/slow.log"), ServerNames: []string{}},
		{Software: "mariadb", Kind: "error", Path: "/var/log/mariadb/mariadb.log", Readable: true, ServerNames: []string{}},
		{Software: "php-fpm", Kind: "error", Path: "/var/log/php-fpm/error.log", Readable: true, ServerNames: []string{}},
		{Software: "php", Kind: "error", Path: "/var/log/php-fpm/www-error.log", Readable: true, ServerNames: []string{}},
		{Software: "php-fpm", Kind: "slow", Path: "/var/log/php-fpm/www-slow.log", Readable: true, ServerNames: []string{}},
		// rsyslog のログがあれば、journald は候補にしない
		{Software: "system", Kind: "system", Path: "/var/log/messages", Readable: true, ServerNames: []string{}},
		{Software: "system", Kind: "auth", Path: "/var/log/secure", Readable: true, ServerNames: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("候補が違う:\n%s", gotJSON)
	}
}

// Debian 系: php の版ごとの設定・$pool、MariaDB の [mariadb] のセクション（[client] は読まない）、rsyslog の無い OS は journald
func TestDiscoverMoreLogsDebian(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/php/8.2/fpm/php-fpm.conf"), "[global]\nerror_log = /var/log/php8.2-fpm.log\n")
	write(t, filepath.Join(root, "etc/php/8.2/fpm/pool.d/www.conf"), "[www]\n;slowlog = log/$pool.log.slow\nslowlog = /var/log/php-fpm-$pool.slow.log\n")
	write(t, filepath.Join(root, "etc/php/8.2/cli/php.ini"), "[PHP]\nerror_log = \"/var/log/php/cli_errors.log\"\n")
	write(t, filepath.Join(root, "etc/php/8.2/fpm/php.ini"), "[PHP]\nerror_log = syslog\n")
	write(t, filepath.Join(root, "etc/mysql/mariadb.conf.d/50-server.cnf"), "[client]\nlog-error = /var/log/client.log\n[mariadb]\nlog_error = /var/log/mysql/error.log\n")
	write(t, filepath.Join(root, "var/log/php8.2-fpm.log"), "")
	write(t, filepath.Join(root, "var/log/mysql/error.log"), "")
	write(t, filepath.Join(root, "var/log/journal/0123/system.journal"), "")

	got := discoverLogs(t, root)
	want := []LogCandidate{
		{Software: "mariadb", Kind: "error", Path: "/var/log/mysql/error.log", Readable: true, ServerNames: []string{}},
		{Software: "php-fpm", Kind: "slow", Path: "/var/log/php-fpm-www.slow.log", Error: strp("not_found:/var/log/php-fpm-www.slow.log"), ServerNames: []string{}},
		{Software: "php", Kind: "error", Path: "/var/log/php/cli_errors.log", Error: strp("not_found:/var/log/php/cli_errors.log"), ServerNames: []string{}},
		{Software: "php-fpm", Kind: "error", Path: "/var/log/php8.2-fpm.log", Readable: true, ServerNames: []string{}},
		{Software: "system", Kind: "auth", Path: "journald", Readable: true, ServerNames: []string{}},
		{Software: "system", Kind: "system", Path: "journald", Readable: true, ServerNames: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("候補が違う:\n%s", gotJSON)
	}

	// journald の記録を読めなければ permission_denied:journald
	if os.Geteuid() != 0 {
		os.Chmod(filepath.Join(root, "var/log/journal/0123"), 0)
		t.Cleanup(func() { os.Chmod(filepath.Join(root, "var/log/journal/0123"), 0o755) })
		for _, c := range discoverLogs(t, root) {
			if c.Path == "journald" && (c.Readable || *c.Error != "permission_denied:journald") {
				t.Fatalf("got %+v", c)
			}
		}
	}
}

func TestReadINI(t *testing.T) {
	got := readINI([]byte("; 注釈\n[www]\nslowlog = /a.log ; 注釈\nphp_admin_value[error_log] = \"/b;c.log\"\n# x = y\nbad line\n[MySQLd]\nlog-error=/c.log\n"))
	want := []iniEntry{{"www", "slowlog", "/a.log"}, {"www", "php_admin_value[error_log]", "/b;c.log"}, {"mysqld", "log-error", "/c.log"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
