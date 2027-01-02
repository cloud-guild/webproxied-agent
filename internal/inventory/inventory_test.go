package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/apps"
	"github.com/cloud-guild/webproxied-agent/internal/command"
)

func TestParseDpkg(t *testing.T) {
	out := "ii \tnginx\t1.24.0-2ubuntu7\tnginx\t1.24.0-2ubuntu7\tamd64\n" +
		"rc \told\t1.0\told\t1.0\tall\n" +
		"hi \tcurl\t7.88.1-10+deb12u15\tcurl\t7.88.1-10+deb12u15\tamd64\n" +
		"hc \theld-config\t1.0\theld-config\t1.0\tall\n" +
		"iU \tunpacked\t1.0\tunpacked\t1.0\tall\n" +
		"ii \tlibc6:amd64\t2.39-0ubuntu8\tglibc\t2.39-0ubuntu8\tamd64\n" +
		"ii \tlibfoo1\t1.2+b1\t\t\tarm64\n"
	want := []Package{
		{"nginx", "1.24.0-2ubuntu7", "amd64", "nginx", "1.24.0-2ubuntu7"},
		{"curl", "7.88.1-10+deb12u15", "amd64", "curl", "7.88.1-10+deb12u15"},
		{"libc6", "2.39-0ubuntu8", "amd64", "glibc", "2.39-0ubuntu8"},
		{"libfoo1", "1.2+b1", "arm64", "libfoo1", "1.2+b1"},
	}
	if got := ParseDpkg([]byte(out)); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestParseRPM(t *testing.T) {
	out := "openssl-libs\t1:3.0.7-27.el9\tx86_64\topenssl-3.0.7-27.el9.src.rpm\n" +
		"gpg-pubkey\t0:3228467c-613798eb\t(none)\t(none)\n" +
		"bash\t0:5.1.8-9.el9\tx86_64\tbash-5.1.8-9.el9.src.rpm\n" +
		"odd\t0:1-1\tnoarch\t(none)\n"
	want := []Package{
		{"openssl-libs", "1:3.0.7-27.el9", "x86_64", "openssl", "1:3.0.7-27.el9"},
		{"bash", "5.1.8-9.el9", "x86_64", "bash", "5.1.8-9.el9"},
		{"odd", "1-1", "noarch", "odd", "1-1"},
	}
	if got := ParseRPM([]byte(out)); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected: %+v", got)
	}
}

// サブパッケージ（perl-AutoLoader・perl-Errno）のソースの版は、自分の版ではなく、ソース RPM の版にする。
// エポックは、版-リリースがソースと同じパッケージ（perl-interpreter・perl-libs）から取る
func TestParseRPMSourceVersion(t *testing.T) {
	out := "perl-AutoLoader\t0:5.74-515.el10_2\tnoarch\tperl-5.40.2-515.el10_2.src.rpm\n" +
		"perl-Errno\t0:1.38-515.el10_2\tx86_64\tperl-5.40.2-515.el10_2.src.rpm\n" +
		"perl-interpreter\t4:5.40.2-515.el10_2\tx86_64\tperl-5.40.2-515.el10_2.src.rpm\n" +
		"perl-libs\t4:5.40.2-515.el10_2\tx86_64\tperl-5.40.2-515.el10_2.src.rpm\n" +
		// 版-リリースがソースと同じパッケージが無ければ、エポックは付けない
		"python3-foo\t2:1.0-1.el10\tnoarch\tfoo-2.0-1.el10.src.rpm\n" +
		// 同じ版でもエポックが0なら付けない
		"glibc-common\t0:2.39-58.el10\tx86_64\tglibc-2.39-58.el10.src.rpm\n" +
		"glibc\t0:2.39-58.el10\tx86_64\tglibc-2.39-58.el10.src.rpm\n" +
		// SOURCERPM の形が違えば、パッケージの版のまま
		"odd\t3:1-1\tnoarch\tbroken.rpm\n"
	want := []Package{
		{"perl-AutoLoader", "5.74-515.el10_2", "noarch", "perl", "4:5.40.2-515.el10_2"},
		{"perl-Errno", "1.38-515.el10_2", "x86_64", "perl", "4:5.40.2-515.el10_2"},
		{"perl-interpreter", "4:5.40.2-515.el10_2", "x86_64", "perl", "4:5.40.2-515.el10_2"},
		{"perl-libs", "4:5.40.2-515.el10_2", "x86_64", "perl", "4:5.40.2-515.el10_2"},
		{"python3-foo", "2:1.0-1.el10", "noarch", "foo", "2.0-1.el10"},
		{"glibc-common", "2.39-58.el10", "x86_64", "glibc", "2.39-58.el10"},
		{"glibc", "2.39-58.el10", "x86_64", "glibc", "2.39-58.el10"},
		{"odd", "3:1-1", "noarch", "odd", "3:1-1"},
	}
	if got := ParseRPM([]byte(out)); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected:\n got %+v\nwant %+v", got, want)
	}
}

func TestEpochGreater(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1", "", true}, {"10", "9", true}, {"9", "10", false}, {"4", "4", false}} {
		if got := epochGreater(c.a, c.b); got != c.want {
			t.Errorf("epochGreater(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestParseAPK(t *testing.T) {
	db := "C:Q1abc\nP:musl\nV:1.2.5-r0\nA:x86_64\nS:1\no:musl\n\nP:ssl_client\nV:1.36.1-r29\nA:x86_64\no:busybox\n\nP:noorigin\nV:1-r0\nA:x86_64\n"
	want := []Package{
		{"musl", "1.2.5-r0", "x86_64", "musl", "1.2.5-r0"},
		{"ssl_client", "1.36.1-r29", "x86_64", "busybox", "1.36.1-r29"},
		{"noorigin", "1-r0", "x86_64", "noorigin", "1-r0"},
	}
	if got := ParseAPK(strings.NewReader(db)); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestParseUnits(t *testing.T) {
	// 入っていないユニット（not-found）は除く。止めてあるユニット（masked）は入っているので残す
	out := "nginx.service loaded active running A high performance web server\n● php8.3-fpm.service loaded failed failed The PHP 8.3 FastCGI\ncron.timer loaded active waiting x\n" +
		"ntpd.service not-found inactive dead ntpd.service\n● auditd.service not-found inactive dead auditd.service\napache2.service masked inactive dead apache2.service\n"
	want := []Service{{"nginx", "active", "running"}, {"php8.3-fpm", "failed", "failed"}, {"apache2", "inactive", "dead"}}
	if got := ParseUnits([]byte(out)); !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected: %+v", got)
	}
}

// fake は、決まった出力を返すコマンドの差し替え。実行されたコマンドを記録する。
type fake struct {
	available map[string]bool
	outputs   map[string]string
	globs     map[string][]string
	ran       []string
}

func (f *fake) collector(root string) *Collector {
	return &Collector{
		Root: root,
		Run: func(_ context.Context, _ command.Options, name string, args ...string) ([]byte, error) {
			key := strings.Join(append([]string{name}, args...), " ")
			f.ran = append(f.ran, key)
			if out, ok := f.outputs[key]; ok {
				return []byte(out), nil
			}
			return nil, errors.New("not found")
		},
		LookPath: func(name string) (string, error) {
			if f.available[name] {
				return "/usr/bin/" + name, nil
			}
			return "", command.ErrNotFound
		},
		Glob: func(pattern string) ([]string, error) { return f.globs[pattern], nil },
	}
}

func TestCollect(t *testing.T) {
	f := &fake{
		available: map[string]bool{"dpkg-query": true, "nginx": true, "php": true, "mysqld": true, "redis-server": true, "node": true, "systemctl": true},
		outputs: map[string]string{
			"dpkg-query -W -f=${db:Status-Abbrev}\t${binary:Package}\t${Version}\t${source:Package}\t${source:Version}\t${Architecture}\n": "ii \tzlib1g\t1.3\tzlib\t1.3\tamd64\nii \tbash\t5.2\t\t\tamd64\n",
			"/usr/bin/nginx -v":                             "nginx version: nginx/1.24.0 (Ubuntu)\n",
			"/usr/bin/php -v":                               "PHP 8.3.6 (cli) (built: Apr 15 2024)\nCopyright (c) The PHP Group\n",
			"/usr/bin/mysqld --version":                     "/usr/sbin/mysqld  Ver 10.11.6-MariaDB-0+deb12u1 for debian-linux-gnu on x86_64 (Debian 12)\n",
			"/usr/lib/postgresql/15/bin/postgres --version": "postgres (PostgreSQL) 15.6 (Debian 15.6-0+deb12u1)\n",
			"/usr/lib/postgresql/16/bin/postgres --version": "postgres (PostgreSQL) 16.2\n",
			"/usr/bin/redis-server --version":               "Redis server v=7.0.15 sha=00000000:0 malloc=jemalloc-5.3.0 bits=64\n",
			"/usr/bin/node --version":                       "v20.11.1\n",
			"systemctl list-units --type=service --all --no-legend --no-pager --plain": "nginx.service loaded active running nginx\n",
		},
		globs: map[string][]string{"/usr/lib/postgresql/*/bin/postgres": {"/usr/lib/postgresql/15/bin/postgres", "/usr/lib/postgresql/16/bin/postgres"}},
	}

	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\nVERSION=\"24.04.1 LTS (Noble Numbat)\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n"), 0o644)
	inv := f.collector(root).Collect(context.Background())

	if want := (OSRelease{"ubuntu", "debian", "24.04", "24.04.1 LTS (Noble Numbat)", "Ubuntu 24.04.1 LTS"}); inv.OSRelease != want {
		t.Errorf("os_release: %+v", inv.OSRelease)
	}
	if want := []Package{{"bash", "5.2", "amd64", "bash", "5.2"}, {"zlib1g", "1.3", "amd64", "zlib", "1.3"}}; !reflect.DeepEqual(inv.Packages, want) {
		t.Errorf("packages: %+v", inv.Packages)
	}
	want := []Middleware{{"nginx", "1.24.0"}, {"php", "8.3.6"}, {"mariadb", "10.11.6"}, {"postgresql", "15.6"}, {"postgresql", "16.2"}, {"redis", "7.0.15"}, {"node", "20.11.1"}}
	if !reflect.DeepEqual(inv.Middleware, want) {
		t.Errorf("middleware: %+v", inv.Middleware)
	}
	if len(inv.Services) != 1 || inv.Services[0].Name != "nginx" || inv.CollectedAt.IsZero() {
		t.Errorf("services: %+v", inv)
	}
	// sshd が入っていなければ installed だけ。Ubuntu は /run/reboot-required で調べる
	if data, _ := json.Marshal(inv.SSH); string(data) != `{"installed":false}` {
		t.Errorf("ssh: %s", data)
	}
	if data, _ := json.Marshal(inv.Reboot); string(data) != `{"required":false,"method":"reboot-required","packages":[]}` {
		t.Errorf("reboot: %s", data)
	}

	// 実行するのは、決まったコマンドだけ
	allowed := map[string]bool{"dpkg-query": true, "nginx": true, "php": true, "mysqld": true, "postgres": true, "redis-server": true, "node": true, "systemctl": true}
	for _, ran := range f.ran {
		if !allowed[filepath.Base(strings.Fields(ran)[0])] {
			t.Errorf("決まっていないコマンドを実行した: %s", ran)
		}
	}
}

func TestCollectDpkgEmptyFallsBackToRPM(t *testing.T) {
	f := &fake{
		available: map[string]bool{"dpkg-query": true, "rpm": true},
		outputs: map[string]string{
			"rpm -qa --qf %{NAME}\t%{EPOCHNUM}:%{VERSION}-%{RELEASE}\t%{ARCH}\t%{SOURCERPM}\n": "bash\t0:5.1.8-9.el9\tx86_64\tbash-5.1.8-9.el9.src.rpm\n",
		},
	}
	if inv := f.collector(t.TempDir()).Collect(context.Background()); len(inv.Packages) != 1 || inv.Packages[0].Name != "bash" {
		t.Fatalf("dpkgが空のとき、rpmを試さない: %+v", inv.Packages)
	}
}

func TestCollectFailures(t *testing.T) {
	const (
		dpkg = "ii \tbash\t5.2\tbash\t5.2\tamd64\nii \tzlib"
		rpm  = "bash\t0:5.1.8-9.el9\tx86_64\tbash-5.1.8-9.el9.src.rpm\nopenssl-libs\t1:3.0\tx86_64\topenss"
		unit = "nginx.service loaded active running nginx\n"
	)
	type result struct {
		out string
		err error
	}
	timeout := context.DeadlineExceeded
	cases := []struct {
		name      string
		results   map[string]result
		want      []string
		unwanted  []string
		truncated bool
	}{
		{"dpkg が途中まで", map[string]result{"dpkg-query": {dpkg, timeout}}, []string{`"packages":[{"name":"bash"`, `"packages_truncated":true`}, nil, true},
		{"rpm が途中まで", map[string]result{"rpm": {rpm, timeout}}, []string{`"packages":[{"name":"bash"`, `"packages_truncated":true`}, []string{"openssl"}, true},
		{"dpkg を読めない", map[string]result{"dpkg-query": {"", timeout}}, nil, []string{`"packages"`, `"packages_truncated"`}, false},
		{"rpm を読めない", map[string]result{"rpm": {"", timeout}}, nil, []string{`"packages"`, `"packages_truncated"`}, false},
		{"dpkg を読めず rpm が空", map[string]result{"dpkg-query": {"", timeout}, "rpm": {"", nil}}, nil, []string{`"packages"`}, false},
		{"dpkg を読めず rpm を読めた", map[string]result{"dpkg-query": {"", timeout}, "rpm": {rpm, nil}}, []string{`"packages":[{"name":"bash"`}, []string{`"packages_truncated"`}, false},
		{"サービスを読めない", map[string]result{"systemctl": {"", timeout}}, nil, []string{`"services"`}, false},
		{"サービスが途中まで", map[string]result{"systemctl": {unit, timeout}}, nil, []string{`"services"`}, false},
		{"systemctl が無い", nil, []string{`"services":[]`}, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := (&fake{available: map[string]bool{}}).collector(t.TempDir())
			c.LookPath = func(name string) (string, error) {
				if _, ok := tc.results[name]; ok {
					return "/usr/bin/" + name, nil
				}
				return "", command.ErrNotFound
			}
			c.Run = func(_ context.Context, _ command.Options, name string, _ ...string) ([]byte, error) {
				return []byte(tc.results[name].out), tc.results[name].err
			}
			inv := c.Collect(context.Background())
			data, _ := json.Marshal(inv)
			for _, s := range tc.want {
				if !strings.Contains(string(data), s) {
					t.Errorf("%s が無い: %s", s, data)
				}
			}
			for _, s := range tc.unwanted {
				if strings.Contains(string(data), s) {
					t.Errorf("%s がある: %s", s, data)
				}
			}
			if inv.PackagesTruncated != tc.truncated {
				t.Errorf("truncated=%v", inv.PackagesTruncated)
			}
		})
	}
}

func TestCollectAPKAndLimit(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "lib/apk/db"), 0o755)
	var db strings.Builder
	for i := 0; i < MaxPackages+5; i++ {
		db.WriteString("P:pkg\nV:1\nA:x86_64\n\n")
	}
	os.WriteFile(filepath.Join(root, "lib/apk/db/installed"), []byte(db.String()), 0o644)

	inv := (&fake{}).collector(root).Collect(context.Background())
	if len(inv.Packages) != MaxPackages || !inv.PackagesTruncated {
		t.Fatalf("上限で切らない: %d %v", len(inv.Packages), inv.PackagesTruncated)
	}
	if inv.Middleware == nil || inv.Services == nil {
		t.Fatal("空のときは、nullではなく空の配列にする")
	}
}

// 一度も指定されていなければ applications を送らず、空の指定なら空の配列を送る
func TestApplicationsJSON(t *testing.T) {
	data, _ := json.Marshal(Inventory{})
	if strings.Contains(string(data), `"applications"`) {
		t.Fatalf("unexpected: %s", data)
	}

	empty := []apps.Application{}
	data, _ = json.Marshal(Inventory{Applications: &empty})
	if !strings.Contains(string(data), `"applications":[]`) {
		t.Fatalf("unexpected: %s", data)
	}
}

// app_candidates は、いつも送る（候補が無ければ空の配列）
func TestAppCandidatesJSON(t *testing.T) {
	inv := (&fake{}).collector(t.TempDir()).Collect(context.Background())
	data, _ := json.Marshal(inv)
	if !strings.Contains(string(data), `"app_candidates":[]`) {
		t.Fatalf("空の配列にしない: %s", data)
	}

	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "var/www/site"), 0o755)
	os.WriteFile(filepath.Join(root, "var/www/site/composer.lock"), []byte("{}"), 0o644)
	c := (&fake{}).collector(root)
	c.Candidates = &apps.Discoverer{Root: root, Timeout: 10 * time.Second}
	data, _ = json.Marshal(c.Collect(context.Background()))
	want := `"app_candidates":[{"path":"/var/www/site","kinds":["composer"],"sources":["scan"],"server_names":[],"readable":true}]`
	if !strings.Contains(string(data), want) {
		t.Fatalf("got %s", data)
	}
}

// 前回の探索が終わっていない（Discover が nil）ときは、app_candidates を null で送る（送り先は前の候補を残す）
func TestAppCandidatesNull(t *testing.T) {
	data, _ := json.Marshal(Inventory{AppCandidates: nil})
	if !strings.Contains(string(data), `"app_candidates":null`) {
		t.Fatalf("got %s", data)
	}
}
