package osupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

const (
	id1 = "0b9f6c1e-8d57-4f0e-9a40-2f6b1c3d4e5f"
	id2 = "1c9f6c1e-8d57-4f0e-9a40-2f6b1c3d4e5f"
)

type fixture struct {
	*Manager
	t      *testing.T
	now    time.Time
	active string
}

func newFixture(t *testing.T, enabled bool) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, now: time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), active: "activating"}
	f.Manager = &Manager{
		RequestDir: filepath.Join(root, "os-update"), StateDir: filepath.Join(root, "state"), BootIDPath: filepath.Join(root, "boot_id"),
		Now: func() time.Time { return f.now },
		Run: func(context.Context, command.Options, string, ...string) ([]byte, error) {
			return []byte(f.active + "\n"), nil
		},
	}
	if err := os.Mkdir(f.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.boot("boot-1")
	if enabled {
		f.put("helper", "version=1\nmanager=dnf\n")
	}
	return f
}

func (f *fixture) boot(id string) {
	f.t.Helper()
	if err := os.WriteFile(f.BootIDPath, []byte(id+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) put(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.StateDir, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) state(id, state, extra string) {
	f.t.Helper()
	f.put("run", "id="+id+"\naction=upgrade\nstate="+state+"\nboot_id=boot-1\nstarted_at=2026-12-29T00:00:00Z\n"+extra)
}

func (f *fixture) handle(id, extra string) {
	f.t.Helper()
	fields := map[string]json.RawMessage{
		"id": json.RawMessage(`"` + id + `"`), "action": json.RawMessage(`"upgrade"`), "reboot": json.RawMessage(`"never"`),
		"exclude": json.RawMessage(`["mariadb*"]`), "not_after": json.RawMessage(`"2026-12-29T01:00:00Z"`),
	}
	if extra != "" {
		if err := json.Unmarshal([]byte("{"+extra+"}"), &fields); err != nil {
			f.t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(fields)
	f.Handle(f.t.Context(), raw, "")
}

func (f *fixture) request() string {
	data, err := os.ReadFile(filepath.Join(f.RequestDir, "request"))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *fixture) want(id, state, reason string) *Run {
	f.t.Helper()
	run := f.Report(f.t.Context()).Run
	if run == nil {
		f.t.Fatal("run がありません")
	}
	got := ""
	if run.Error != nil {
		got = *run.Error
	}
	if run.ID != id || run.State != state || got != reason {
		f.t.Fatalf("got %s %s %q, want %s %s %q", run.ID, run.State, got, id, state, reason)
	}
	return run
}

func TestDisabled(t *testing.T) {
	f := newFixture(t, false)
	data, _ := json.Marshal(f.Report(t.Context()))
	if string(data) != `{"enabled":false,"error":null,"available":null,"run":null}` {
		t.Fatal(string(data))
	}
	f.handle(id1, "")
	f.want(id1, "rejected", "disabled")
	if f.request() != "" || f.Report(t.Context()).Enabled {
		t.Fatal("無効なのに依頼を渡しました")
	}
}

func TestLifecycle(t *testing.T) {
	f := newFixture(t, true)
	f.Report(t.Context())
	if f.Active() {
		t.Fatal("active")
	}
	f.handle(id1, "")
	want := "id=" + id1 + "\naction=upgrade\nreboot=never\nnot_after=1798506000\nexclude=mariadb*\n"
	if f.request() != want {
		t.Fatalf("got %q", f.request())
	}
	if !f.Active() || !f.Changed(t.Context()) {
		t.Fatal("渡した後は、すぐ送ります")
	}
	f.want(id1, "accepted", "")

	os.Remove(filepath.Join(f.RequestDir, "request"))
	f.handle(id1, "")
	if f.request() != "" {
		t.Fatal("続けて書き直しました")
	}
	f.now = f.now.Add(time.Minute)
	f.handle(id1, "")
	if f.request() != want {
		t.Fatal("始まらないときに書き直しません")
	}

	f.state(id1, "running", "")
	if !f.Changed(t.Context()) {
		t.Fatal("changed")
	}
	f.want(id1, "running", "")
	os.Remove(filepath.Join(f.RequestDir, "request"))
	f.now = f.now.Add(time.Minute)
	f.handle(id1, "")
	f.handle(id2, "")
	if f.request() != "" {
		t.Fatal("実行中に依頼を渡しました")
	}
	if !f.Active() || f.Changed(t.Context()) {
		t.Fatal("running")
	}

	f.put("run.packages", "nginx\t1.20.1-1\t1.20.1-2\nkernel\t\t5.14.0-2\nkernel\t5.14.0-0\t\n")
	f.put("run.services", "nginx.service\nphp-fpm.service\n")
	f.put("run.log", "done\x1b\x00\xff\n")
	f.state(id1, "succeeded", "finished_at=2026-12-29T00:05:00Z\nexit_code=0\nerror=\nwarning=\nreboot_required=1\n")
	run := f.want(id1, "succeeded", "")
	data, _ := json.Marshal(run)
	if string(data) != `{"id":"`+id1+`","action":"upgrade","state":"succeeded","started_at":"2026-12-29T00:00:00Z","finished_at":"2026-12-29T00:05:00Z",`+
		`"exit_code":0,"error":null,"warning":null,"packages":[{"name":"nginx","from":"1.20.1-1","to":"1.20.1-2"},{"name":"kernel","from":null,"to":"5.14.0-2"},`+
		`{"name":"kernel","from":"5.14.0-0","to":null}],"truncated":false,"reboot_required":true,"rebooted":false,`+
		`"services_need_restart":["nginx.service","php-fpm.service"],"log":"done\n"}` {
		t.Fatal(string(data))
	}
	if f.Active() {
		t.Fatal("active")
	}

	f.handle(id1, "")
	if f.request() != "" {
		t.Fatal("済んだ依頼を、もう一度渡しました")
	}
	f.Handle(t.Context(), nil, id1)
	if run := f.want(id1, "succeeded", ""); run.Packages != nil || run.Log != nil {
		t.Fatal("受け取られた後も、詳細を送っています")
	}
	f.handle(id2, "")
	f.want(id2, "accepted", "")
}

func TestRequests(t *testing.T) {
	for name, extra := range map[string]string{
		"action":          `"action":"remove"`,
		"reboot":          `"reboot":"always"`,
		"not_after":       `"not_after":"tomorrow"`,
		"far":             `"not_after":"2026-12-30T00:00:01Z"`,
		"option":          `"exclude":["--installroot=/x"]`,
		"newline":         `"exclude":["a\naction=upgrade"]`,
		"glob":            `"exclude":["*"]`,
		"type":            `"exclude":"nginx"`,
		"many":            `"exclude":["a"` + strings.Repeat(`,"a"`, 50) + `]`,
		"null items":      `"exclude":[null]`,
		"service glob":    `"service_exclude":["*"]`,
		"service option":  `"service_exclude":["--now"]`,
		"service newline": `"service_exclude":["a\naction=upgrade"]`,
		"service space":   `"service_exclude":["a b"]`,
		"service type":    `"service_exclude":"nginx"`,
		"service many":    `"service_exclude":["a"` + strings.Repeat(`,"a"`, 50) + `]`,
	} {
		f := newFixture(t, true)
		f.handle(id1, extra)
		f.want(id1, "rejected", "invalid_request")
		if f.request() != "" {
			t.Fatalf("%s: 依頼を渡しました", name)
		}
	}

	f := newFixture(t, true)
	for _, raw := range []string{`null`, `[]`, `"x"`, `{"id":1}`, `{"id":"../x"}`, `{}`} {
		f.Handle(t.Context(), json.RawMessage(raw), "")
		if f.request() != "" || f.Report(t.Context()).Run != nil {
			t.Fatalf("%s を扱いました", raw)
		}
	}

	f.handle(id1, "")
	f.now = f.now.Add(2 * time.Hour)
	f.handle(id1, "")
	f.want(id1, "expired", "")
	if f.request() != "" {
		t.Fatal("期限を過ぎた依頼が残っています")
	}

	f.now = f.now.Add(-2 * time.Hour)
	f.handle(id2, "")
	f.Handle(t.Context(), nil, "")
	if f.request() != "" || f.Report(t.Context()).Run != nil {
		t.Fatal("取り消された依頼が残っています")
	}
}

func TestServiceExclude(t *testing.T) {
	const extra = `"service_exclude":["php*","app@1.service","a\\x2db"]`
	for version, want := range map[string]string{
		"1": "", "2": "service_exclude=php*\nservice_exclude=app@1.service\nservice_exclude=a\\x2db\n",
	} {
		f := newFixture(t, true)
		f.put("helper", "version="+version+"\nmanager=dnf\n")
		f.handle(id1, extra)
		f.want(id1, "accepted", "")
		if _, got, _ := strings.Cut(f.request(), "exclude=mariadb*\n"); got != want {
			t.Fatalf("版%s: got %q, want %q", version, got, want)
		}
	}
}

func TestRestartServices(t *testing.T) {
	restart := func(f *fixture, extra string) {
		t.Helper()
		f.Handle(t.Context(), json.RawMessage(`{"id":"`+id1+`","action":"restart_services","not_after":"2026-12-29T01:00:00Z"`+extra+`}`), "")
	}
	const services = `,"services":["php8.3-fpm.service","app@1","a\\x2db.service"]`

	f := newFixture(t, true)
	f.put("helper", "version=4\nmanager=apt\n")
	restart(f, services+`,"service_exclude":["mariadb"]`)
	f.want(id1, "accepted", "")
	if got := f.request(); got != "id="+id1+"\naction=restart_services\nnot_after=1798506000\n"+
		"service=php8.3-fpm.service\nservice=app@1\nservice=a\\x2db.service\nservice_exclude=mariadb\n" {
		t.Fatalf("got %q", got)
	}
	f.put("run", "id="+id1+"\naction=restart_services\nstate=succeeded\n")
	f.Report(t.Context())
	if f.Sent() {
		t.Fatal("更新していないのに、更新として知らせました")
	}

	f = newFixture(t, true)
	f.put("helper", "version=3\nmanager=apt\n")
	restart(f, services)
	if run := f.want(id1, "rejected", "unsupported"); run.Action != "restart_services" || f.request() != "" {
		t.Fatal("古いスクリプトに依頼を渡しました")
	}

	for name, extra := range map[string]string{
		"none":    ``,
		"null":    `,"services":null`,
		"empty":   `,"services":[]`,
		"glob":    `,"services":["php*"]`,
		"option":  `,"services":["--now"]`,
		"newline": `,"services":["a\nservice=b"]`,
		"blank":   `,"services":[""]`,
		"path":    `,"services":["../a"]`,
		"long":    `,"services":["` + strings.Repeat("a", 256) + `"]`,
		"many":    `,"services":["a"` + strings.Repeat(`,"a"`, 50) + `]`,
		"reboot":  services + `,"reboot":"never"`,
		"exclude": services + `,"exclude":["nginx"]`,
	} {
		f := newFixture(t, true)
		f.put("helper", "version=4\nmanager=apt\n")
		restart(f, extra)
		f.want(id1, "rejected", "invalid_request")
		if f.request() != "" {
			t.Fatalf("%s: 依頼を渡しました", name)
		}
	}
	f = newFixture(t, true)
	f.handle(id1, `"services":["nginx"]`)
	f.want(id1, "rejected", "invalid_request")
}

func TestServicesRestarted(t *testing.T) {
	f := newFixture(t, true)
	f.put("run.services", "docker.service\n")
	f.state(id1, "succeeded", "warning=service_restart_failed\n")
	data, _ := json.Marshal(f.want(id1, "succeeded", ""))
	if strings.Contains(string(data), "services_restarted") || strings.Contains(string(data), "services_failed") {
		t.Fatal(string(data))
	}
	f.put("run.services_restarted", "")
	f.put("run.services_failed", "nginx.service\nphp-fpm.service\n")
	data, _ = json.Marshal(f.want(id1, "succeeded", ""))
	if !strings.Contains(string(data), `"warning":"service_restart_failed"`) ||
		!strings.Contains(string(data), `"services_need_restart":["docker.service"],"services_restarted":[],"services_failed":["nginx.service","php-fpm.service"]`) {
		t.Fatal(string(data))
	}
	f.Handle(t.Context(), nil, id1)
	if run := f.want(id1, "succeeded", ""); run.ServicesFailed == nil {
		t.Fatal("受け取られた後に、サービスの名前を省きました")
	}
}

func TestReboot(t *testing.T) {
	f := newFixture(t, true)
	f.put("run.services", "nginx.service\n")
	f.state(id1, "rebooting", "finished_at=2026-12-29T00:00:00Z\nreboot_required=1\n")
	if run := f.want(id1, "rebooting", ""); run.Rebooted || !f.Active() {
		t.Fatal("rebooting")
	}
	f.now = f.now.Add(11 * time.Minute)
	if run := f.want(id1, "succeeded", ""); run.Rebooted || !*run.RebootRequired {
		t.Fatal("再起動しなかったとき")
	}
	f.boot("boot-2")
	if run := f.want(id1, "succeeded", ""); !run.Rebooted || *run.RebootRequired || len(*run.ServicesNeedRestart) != 0 {
		t.Fatal("再起動したとき")
	}
}

func TestInterrupted(t *testing.T) {
	f := newFixture(t, true)
	f.state(id1, "running", "")
	f.active = "inactive"
	f.want(id1, "failed", "interrupted")
	f.active = "activating"
	f.want(id1, "running", "")
	f.boot("boot-2")
	f.want(id1, "failed", "interrupted")

	f.boot("boot-1")
	f.Run = func(context.Context, command.Options, string, ...string) ([]byte, error) {
		f.state(id1, "succeeded", "")
		return []byte("inactive"), nil
	}
	f.want(id1, "succeeded", "")
}

func TestLocalDoesNotHideRun(t *testing.T) {
	f := newFixture(t, true)
	f.state(id1, "running", "")
	f.handle(id2, `"action":"remove"`)
	f.want(id1, "running", "")
	f.state(id1, "succeeded", "")
	f.want(id2, "rejected", "invalid_request")
	f.Handle(t.Context(), nil, id2)
	if run := f.want(id1, "succeeded", ""); run.Packages == nil {
		t.Fatal("結果の詳細がありません")
	}
	f.handle(id2, "")
	if f.request() != "" {
		t.Fatal("受け取られた依頼を、もう一度扱いました")
	}
}

func TestSentUpgrade(t *testing.T) {
	f := newFixture(t, true)
	sent := func(want bool) {
		t.Helper()
		f.Report(t.Context())
		if got := f.Sent(); got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	sent(false)
	for _, state := range []string{"running", "rebooting", "rejected", "expired"} {
		f.state(id1, state, "")
		sent(false)
	}
	f.state(id1, "succeeded", "")
	sent(true)
	sent(false)
	f.state(id2, "failed", "error=package_manager\n")
	f.Report(t.Context())
	f.Report(t.Context())
	if !f.Sent() || f.Sent() {
		t.Fatal("送れたときに、1回だけ知らせていません")
	}
	f.put("run", "id="+id1+"\naction=check\nstate=succeeded\n")
	sent(false)
}

func TestAvailable(t *testing.T) {
	f := newFixture(t, true)
	f.put("available", "checked_at=2026-12-29T00:00:00Z\nnginx\t1\t2\t1\nbash\t1\t2\t0\n")
	data, _ := json.Marshal(f.Report(t.Context()).Available)
	want := `{"checked_at":"2026-12-29T00:00:00Z","count":2,"security_count":1,"packages":[{"name":"nginx","from":"1","to":"2","security":true},` +
		`{"name":"bash","from":"1","to":"2","security":false}],"truncated":false}`
	if string(data) != want {
		t.Fatal(string(data))
	}
	if f.Report(t.Context()).Available.Packages == nil {
		t.Fatal("届く前に省きました")
	}
	f.Sent()
	if a := f.Report(t.Context()).Available; a.Packages != nil || a.Count != 2 {
		t.Fatal("届いた後も送っています")
	}

	f.put("available", "checked_at=2026-12-29T01:00:00Z\n"+strings.Repeat("p\t\t2\t\n", 501))
	if a := f.Report(t.Context()).Available; a.Count != 501 || len(*a.Packages) != 500 || !a.Truncated || a.SecurityCount != nil {
		t.Fatalf("%+v", a)
	}
}

func TestBrokenState(t *testing.T) {
	for name, text := range map[string]string{"run": "x", "available": "x", "helper": "x"} {
		f := newFixture(t, true)
		f.put(name, text)
		if rep := f.Report(t.Context()); rep.Error == nil || *rep.Error != "unreadable" {
			t.Fatalf("%s: %+v", name, rep)
		}
		f.handle(id1, "")
		if name == "run" && f.request() != "" {
			t.Fatal("状態を読めないのに依頼を渡しました")
		}
	}
}

func TestScripts(t *testing.T) {
	script, err := os.ReadFile("../../packaging/os-update.sh")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../reboot/reboot.go")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?m)^CORE_PACKAGES="([^"]+)"$`).FindSubmatch(script)
	block := regexp.MustCompile(`(?s)var corePackages = \[\]string\{(.*?)\n\}`).FindSubmatch(source)
	if list == nil || block == nil {
		t.Fatal("一覧が見つかりません")
	}
	var names []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(block[1], -1) {
		names = append(names, string(m[1]))
	}
	if got := strings.Join(names, " "); got != string(list[1]) {
		t.Fatalf("再起動が要るパッケージの一覧が違います\n%s\n%s", got, list[1])
	}
	series := regexp.MustCompile(`kernelSeries = regexp\.MustCompile\(("[^"]+")\)`).FindSubmatch(source)
	if series == nil || !strings.Contains(string(script), "\nKERNEL_SERIES="+string(series[1])+"\n") {
		t.Fatal("カーネルの名前の形が違います")
	}
	for _, line := range []string{
		`REQUEST="` + RequestDir + `/request"`, `STATE_DIR="` + StateDir + `"`, `UNIT="` + Unit + `"`,
	} {
		if !strings.Contains(string(script), "\n"+line+"\n") {
			t.Fatalf("%s がありません", line)
		}
	}
	helper := regexp.MustCompile(`(?m)^HELPER_VERSION=(\d+)$`).FindSubmatch(script)
	if helper == nil {
		t.Fatal("HELPER_VERSION がありません")
	}
	if version, _ := strconv.Atoi(string(helper[1])); version < restartHelper {
		t.Fatalf("HELPER_VERSION が %d です", version)
	}

	install, err := os.ReadFile("../../packaging/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	units := regexp.MustCompile(`(?m)^(?:OS_UPDATE_)?UNITS_VERSION=(\d+)$`)
	want := units.FindSubmatch(script)
	got := units.FindAllSubmatch(install, -1)
	if want == nil || len(got) != 2 || string(got[0][1]) != string(want[1]) || string(got[1][1]) != string(want[1]) {
		t.Fatalf("サービスの定義の版が違います: %q %q", want, got)
	}
	for _, name := range []string{"../../.github/workflows/release.yml", "../../scripts/sign-release.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "sha256sum webproxied-agent_linux_* webproxied-agent-os-update;") {
			t.Fatalf("%s の checksums.txt に、更新用スクリプトがありません", name)
		}
	}
}
