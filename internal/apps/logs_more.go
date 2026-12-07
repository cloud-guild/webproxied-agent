package apps

// PHP・php-fpm・MariaDB・システムのログの候補を探す（ログ監視の第2段階。読み取りだけ）。
//
// php.ini の error_log、php-fpm の error_log・slowlog・php_admin_value[error_log]、MariaDB（MySQL）の log_error・slow_query_log_file と、
// よくある場所（/var/log/php-fpm・/var/log/php*-fpm.log・/var/log/mariadb・/var/log/mysql）、システムのログ（syslog・messages・auth.log・secure。
// どちらも無ければ journald）を探す。設定ファイル・ログの中身は送らない。

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloud-guild/webproxied-agent/internal/metrics"
)

// ログのソフトウェアと種類（第2段階）
const (
	LogSoftwarePHP     = "php"
	LogSoftwareFPM     = "php-fpm"
	LogSoftwareMariaDB = "mariadb"
	LogSoftwareSystem  = "system"
	LogKindSlow        = "slow"
	LogKindSystem      = "system"
	LogKindAuth        = "auth"
	// journalPath は、journald から読むシステムのログの path。
	journalPath = metrics.JournalPath
)

var (
	phpINIs    = []string{"/etc/php.ini", "/etc/php.d/*.ini", "/etc/php/*/*/php.ini", "/etc/php/*/*/conf.d/*.ini"}
	fpmConfigs = []string{"/etc/php-fpm.conf", "/etc/php-fpm.d/*.conf", "/etc/php/*/fpm/php-fpm.conf", "/etc/php/*/fpm/pool.d/*.conf"}
	myConfigs  = []string{"/etc/my.cnf", "/etc/my.cnf.d/*.cnf", "/etc/mysql/my.cnf", "/etc/mysql/mariadb.cnf", "/etc/mysql/conf.d/*.cnf",
		"/etc/mysql/mariadb.conf.d/*.cnf", "/etc/mysql/mysql.conf.d/*.cnf"}
	// mySections は、MariaDB・MySQL のサーバーが読むセクション（mariadb-10.11 のような版の付いたものも読む）。
	mySections = []string{"mysqld", "mariadb", "mariadbd", "server", "mysqld_safe"}
)

// iniEntry は、INI 形式の設定の1行（セクション・キー・値）。
type iniEntry struct {
	section, key, value string
}

// readINI は、INI 形式（php.ini・php-fpm・my.cnf）の設定ファイルを読む。; と # から後は注釈。値の引用符は外す。
func readINI(data []byte) []iniEntry {
	var out []iniEntry
	section := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			if end := strings.IndexByte(line, ']'); end > 0 {
				section = strings.ToLower(strings.TrimSpace(line[1:end]))
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		} else if i := strings.IndexAny(value, ";#"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		out = append(out, iniEntry{section: section, key: strings.TrimSpace(key), value: value})
	}

	return out
}

// globFiles は、設定ファイルのパターンを、ファイルのパス（サーバーの上のパス。名前の順）にする。
func (s *state) globFiles(patterns []string) []string {
	var out []string
	for _, p := range patterns {
		matches, err := filepath.Glob(s.sys(p))
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, m := range matches {
			if rel, err := filepath.Rel(s.sys("/"), m); err == nil {
				out = append(out, "/"+filepath.ToSlash(rel))
			}
		}
	}

	return out
}

// addConfigLog は、設定から見つけたログを加える（絶対パスでないもの・syslog などは加えない）。
func (s *state) addConfigLog(software, kind, p string) {
	if !strings.HasPrefix(p, "/") || !usableLogPath(p) {
		return
	}
	s.addLog(logRef{software: software, kind: kind, path: s.logPath(p, "/"), config: true})
}

// phpLogs は、php.ini の error_log を読む。
func (s *state) phpLogs(files *configFiles) {
	for _, f := range s.globFiles(phpINIs) {
		data, ok := files.read(f)
		if !ok {
			continue
		}
		for _, e := range readINI(data) {
			if e.key == "error_log" {
				s.addConfigLog(LogSoftwarePHP, LogKindError, e.value)
			}
		}
	}
}

// fpmLogs は、php-fpm の error_log（global）・slowlog と、プールの php_admin_value[error_log]・php_value[error_log]（PHP のエラーログ）を読む。
func (s *state) fpmLogs(files *configFiles) {
	for _, f := range s.globFiles(fpmConfigs) {
		data, ok := files.read(f)
		if !ok {
			continue
		}
		for _, e := range readINI(data) {
			value := strings.ReplaceAll(e.value, "$pool", e.section)
			key := strings.ReplaceAll(e.key, " ", "")
			switch {
			case key == "error_log" && (e.section == "global" || e.section == ""):
				s.addConfigLog(LogSoftwareFPM, LogKindError, value)
			case key == "slowlog" && e.section != "global":
				s.addConfigLog(LogSoftwareFPM, LogKindSlow, value)
			case key == "php_admin_value[error_log]" || key == "php_value[error_log]":
				s.addConfigLog(LogSoftwarePHP, LogKindError, value)
			}
		}
	}
}

// mySection は、MariaDB・MySQL のサーバーが読むセクションか。
func mySection(section string) bool {
	for _, name := range mySections {
		if section == name || strings.HasPrefix(section, name+"-") {
			return true
		}
	}

	return false
}

// mariadbLogs は、MariaDB・MySQL の log_error・slow_query_log_file（相対パスは datadir から）を読む。
func (s *state) mariadbLogs(files *configFiles) {
	datadir := "/var/lib/mysql"
	type entry struct{ kind, path string }
	var found []entry
	for _, f := range s.globFiles(myConfigs) {
		data, ok := files.read(f)
		if !ok {
			continue
		}
		for _, e := range readINI(data) {
			if !mySection(e.section) || e.value == "" {
				continue
			}
			switch strings.ReplaceAll(e.key, "-", "_") {
			case "datadir":
				if strings.HasPrefix(e.value, "/") {
					datadir = path.Clean(e.value)
				}
			case "log_error":
				found = append(found, entry{LogKindError, e.value})
			case "slow_query_log_file", "log_slow_query_file":
				found = append(found, entry{LogKindSlow, e.value})
			}
		}
	}
	for _, e := range found {
		p := e.path
		if !strings.HasPrefix(p, "/") {
			p = datadir + "/" + p
		}
		s.addConfigLog(LogSoftwareMariaDB, e.kind, p)
	}
}

// scanMoreLogs は、よくある場所の、php-fpm・PHP・MariaDB のログを探す（入れ替えた古いものは除く）。
func (s *state) scanMoreLogs() {
	for _, name := range s.logNames("/var/log/php-fpm") {
		kind, software := "", LogSoftwareFPM
		switch {
		case name == "error.log":
			kind = LogKindError
		case strings.Contains(name, "slow"):
			kind = LogKindSlow
		case strings.Contains(name, "error"):
			// プールの php_admin_value[error_log]（www-error.log）
			kind, software = LogKindError, LogSoftwarePHP
		default:
			continue
		}
		s.addLog(logRef{software: software, kind: kind, path: "/var/log/php-fpm/" + name})
	}
	for _, p := range s.globFiles([]string{"/var/log/php*-fpm.log"}) {
		s.addLog(logRef{software: LogSoftwareFPM, kind: LogKindError, path: p})
	}

	for _, dir := range []string{"/var/log/mariadb", "/var/log/mysql"} {
		for _, name := range s.logNames(dir) {
			kind := ""
			switch {
			case strings.Contains(name, "slow"):
				kind = LogKindSlow
			case strings.Contains(name, "err") || name == "mariadb.log" || name == "mysqld.log":
				kind = LogKindError
			default:
				continue
			}
			s.addLog(logRef{software: LogSoftwareMariaDB, kind: kind, path: dir + "/" + name})
		}
	}
	for _, p := range []string{"/var/log/mysqld.log", "/var/log/mariadb.log"} {
		if s.isFile(p) {
			s.addLog(logRef{software: LogSoftwareMariaDB, kind: LogKindError, path: p})
		}
	}
}

// logNames は、ディレクトリの中の、名前が .log・_log で終わるファイル（隠しファイルを除く。上限まで）。
func (s *state) logNames(dir string) []string {
	entries, err := os.ReadDir(s.sys(dir))
	if err != nil {
		return nil
	}
	var names []string
	for i, e := range entries {
		if i >= maxLogScanFiles {
			break
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || e.IsDir() || !(strings.HasSuffix(name, ".log") || strings.HasSuffix(name, "_log")) {
			continue
		}
		names = append(names, name)
	}

	return names
}

func (s *state) isFile(p string) bool {
	info, err := os.Stat(s.sys(p))
	return err == nil && info.Mode().IsRegular()
}

// systemLogs は、システムのログ（rsyslog の syslog・messages・auth.log・secure）を探す。無ければ journald（記録の場所があるとき）。
func (s *state) systemLogs() {
	system, auth := false, false
	for _, f := range []struct{ path, kind string }{
		{"/var/log/syslog", LogKindSystem}, {"/var/log/messages", LogKindSystem},
		{"/var/log/auth.log", LogKindAuth}, {"/var/log/secure", LogKindAuth},
	} {
		if s.isFile(f.path) {
			s.addLog(logRef{software: LogSoftwareSystem, kind: f.kind, path: f.path})
			system = system || f.kind == LogKindSystem
			auth = auth || f.kind == LogKindAuth
		}
	}
	if system && auth {
		return
	}

	journal := false
	for _, dir := range []string{"/var/log/journal", "/run/log/journal"} {
		if info, err := os.Stat(s.sys(dir)); err == nil && info.IsDir() {
			journal = true
		}
	}
	if !journal {
		return
	}
	if !system {
		s.addLog(logRef{software: LogSoftwareSystem, kind: LogKindSystem, path: journalPath})
	}
	if !auth {
		s.addLog(logRef{software: LogSoftwareSystem, kind: LogKindAuth, path: journalPath})
	}
}

// moreLogs は、第2段階のログの候補を探す。
func (s *state) moreLogs() {
	files := newConfigFiles(s)
	s.phpLogs(files)
	s.fpmLogs(files)
	s.mariadbLogs(files)
	s.scanMoreLogs()
	s.systemLogs()
}
