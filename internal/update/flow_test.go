package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const (
	stepEnv = "UPDATE_TEST_STEP"
	siteEnv = "UPDATE_TEST_SITE"
	keyEnv  = "UPDATE_TEST_KEY"
	trailer = "\nupdate-test-version="
	assets  = "https://github.com/cloud-guild/webproxied-agent/releases/download/"
)

func TestMain(m *testing.M) {
	syscall.Umask(0o022)
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println(ownVersion())
		os.Exit(0)
	}
	if step := os.Getenv(stepEnv); step != "" {
		os.Exit(runStep(step))
	}
	os.Exit(m.Run())
}

func ownVersion() string {
	self, err := executable()
	if err != nil {
		return err.Error()
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return err.Error()
	}
	return string(data[bytes.LastIndex(data, []byte(trailer))+len(trailer):])
}

func runStep(step string) int {
	ExtraKeys = os.Getenv(keyEnv)
	changed, err := false, error(nil)
	switch step {
	case "apply", "request", "stale":
		client := HTTPClient()
		client.Transport = site(os.Getenv(siteEnv))
		current := ownVersion()
		if step == "stale" {
			current = "v1.0.0"
		}
		changed, err = Apply(context.Background(), client, current, step == "request")
	case "start":
		changed, err = CheckRollback(ownVersion())
	case "user":
		err = CheckUser()
	case "healthy":
		ConfirmHealthy()
	}
	fmt.Printf("%v", changed)
	if err != nil {
		fmt.Fprint(os.Stderr, err)
		return 1
	}
	return 0
}

type site string

func (s site) RoundTrip(r *http.Request) (*http.Response, error) {
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r}
	name := filepath.Base(r.URL.Path)
	if to, err := os.ReadFile(filepath.Join(string(s), name+".redirect")); err == nil {
		res.StatusCode, res.Body = http.StatusFound, http.NoBody
		res.Header.Set("Location", string(to))
		return res, nil
	}
	data, err := os.ReadFile(filepath.Join(string(s), name))
	if err != nil {
		res.StatusCode, res.Body = http.StatusNotFound, http.NoBody
		return res, nil
	}
	res.Body = io.NopCloser(bytes.NewReader(data))
	return res, nil
}

type flow struct {
	t       *testing.T
	self    string
	site    string
	base    []byte
	private ed25519.PrivateKey
	key     string
}

func newFlow(t *testing.T) *flow {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("実行ファイルの置き換えは、Linux で確かめる")
	}
	running, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(running)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &flow{
		t: t, self: filepath.Join(t.TempDir(), "webproxied-agent"), site: t.TempDir(), base: base,
		private: private, key: base64.StdEncoding.EncodeToString(public),
	}
	f.write(f.self, f.binary("v1.0.0"), 0o755)
	return f
}

func (f *flow) write(path string, data []byte, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *flow) binary(version string) []byte {
	return append(bytes.Clone(f.base), trailer+version...)
}

func (f *flow) put(name string, data []byte) {
	f.t.Helper()
	f.write(filepath.Join(f.site, name), data, 0o644)
}

func (f *flow) sign(tag, signed string, listed []byte) {
	f.t.Helper()
	sums := fmt.Appendf(nil, "version: %s\n%x  %s\n", signed, sha256.Sum256(listed), AssetName())
	f.put("checksums.txt", sums)
	f.put("checksums.txt.sig", ed25519.Sign(f.private, sums))
	f.latest(tag, assets+tag+"/")
}

func (f *flow) latest(tag, base string) {
	f.t.Helper()
	type asset struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	}
	var list []asset
	for _, name := range []string{"checksums.txt", "checksums.txt.sig", AssetName()} {
		list = append(list, asset{name, base + name})
	}
	data, err := json.Marshal(map[string]any{"tag_name": tag, "assets": list})
	if err != nil {
		f.t.Fatal(err)
	}
	f.put("latest", data)
}

func (f *flow) release(version string) {
	f.t.Helper()
	f.put(AssetName(), f.binary(version))
	f.sign(version, version, f.binary(version))
}

func (f *flow) run(step string) (changed bool, failure string) {
	f.t.Helper()
	cmd := exec.Command(f.self)
	cmd.Env = append(os.Environ(), stepEnv+"="+step, siteEnv+"="+f.site, keyEnv+"="+f.key, "GORACE=atexit_sleep_ms=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() == 0 {
		f.t.Fatalf("%s を動かせませんでした: %v", step, err)
	}
	return string(out) == "true", stderr.String()
}

func (f *flow) expect(step string, changed bool, failure string) {
	f.t.Helper()
	got, message := f.run(step)
	if got != changed || failure == "" && message != "" || !strings.Contains(message, failure) {
		f.t.Fatalf("%s: 変わった=%v %q（期待 %v %q）", step, got, message, changed, failure)
	}
}

func (f *flow) installed(version string) {
	f.t.Helper()
	data, err := os.ReadFile(f.self)
	if err != nil || !bytes.Equal(data, f.binary(version)) {
		f.t.Fatalf("実行ファイルが %s ではありません（%v）", version, err)
	}
	if info, err := os.Stat(f.self); err != nil || info.Mode().Perm() != 0o755 {
		f.t.Fatalf("実行ファイルの権限が違います: %v %v", info, err)
	}
}

func (f *flow) leftovers(want ...string) {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(f.self))
	if err != nil {
		f.t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		if name := strings.TrimPrefix(entry.Name(), filepath.Base(f.self)); name != "" {
			got = append(got, name)
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		f.t.Fatalf("残ったファイル %q（期待 %q）", got, want)
	}
}

func TestUpdateAndConfirm(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")

	f.expect("apply", true, "")
	f.installed("v1.1.0")
	f.leftovers(".old", ".update-pending")

	f.expect("start", false, "")
	f.expect("healthy", false, "")
	f.leftovers()
	for range RollbackAttempts + 1 {
		f.expect("start", false, "")
	}
	f.expect("apply", false, "")
	f.installed("v1.1.0")
}

func TestUpdateRollback(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	f.expect("apply", true, "")
	for range RollbackAttempts {
		f.expect("start", false, "")
		f.installed("v1.1.0")
	}
	f.expect("start", true, "")
	f.installed("v1.0.0")
	f.leftovers(".update-failed")
	f.expect("start", false, "")
}

func TestFailedVersionIsNotRetried(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	fail := func(step string) {
		t.Helper()
		f.expect(step, true, "")
		for range RollbackAttempts {
			f.expect("start", false, "")
		}
		f.expect("start", true, "")
		f.installed("v1.0.0")
	}
	fail("apply")
	f.expect("apply", false, "自動では入れません")
	f.installed("v1.0.0")
	fail("request")
	f.expect("apply", false, "自動では入れません")

	f.release("v1.2.0")
	f.expect("apply", true, "")
	f.installed("v1.2.0")
	f.expect("start", false, "")
	f.expect("healthy", false, "")
	f.leftovers()
}

func TestRollbackInterrupted(t *testing.T) {
	f := newFlow(t)
	f.write(f.self+".update-pending", fmt.Append(nil, RollbackAttempts), 0o644)
	f.write(f.self+".update-failed", []byte("v1.1.0"), 0o644)
	f.release("v1.1.0")
	f.expect("start", false, "控えが無い")
	f.expect("apply", false, "自動では入れません")
	f.installed("v1.0.0")
}

func TestHealthyBeforeStart(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	f.expect("apply", true, "")
	f.expect("healthy", false, "")
	f.leftovers(".old", ".update-pending")
	for range RollbackAttempts {
		f.expect("start", false, "")
	}
	f.expect("start", true, "")
	f.installed("v1.0.0")
}

func TestApplyBeforeRestart(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	f.expect("apply", true, "")
	f.expect("stale", true, "")
	f.installed("v1.1.0")
	for range RollbackAttempts {
		f.expect("start", false, "")
	}
	f.expect("start", true, "")
	f.installed("v1.0.0")
}

func TestCountWithReadOnlyMarker(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	f.expect("apply", true, "")
	if err := os.Chmod(f.self+".update-pending", 0o444); err != nil {
		t.Fatal(err)
	}
	f.expect("start", false, "")
	f.expect("healthy", false, "")
	f.leftovers()
}

func TestCheckUser(t *testing.T) {
	f := newFlow(t)
	f.expect("user", false, "")
	if os.Geteuid() != 0 {
		t.Skip("持ち主を変えるには root が要るため")
	}
	if err := os.Chown(filepath.Dir(f.self), 12345, 12345); err != nil {
		t.Fatal(err)
	}
	f.expect("user", false, "sudo -u '#12345' "+f.self+" update")
}

func TestReplaceInterrupted(t *testing.T) {
	f := newFlow(t)
	f.write(f.self+".update-failed", []byte("v1.1.0"), 0o644)
	f.write(f.self+".update-pending", []byte("0"), 0o644)
	if err := os.Link(f.self, f.self+".old"); err != nil {
		t.Fatal(err)
	}
	f.release("v1.1.0")
	f.expect("start", false, "")
	f.installed("v1.0.0")
	f.expect("healthy", false, "")
	f.leftovers(".update-failed")
	f.expect("apply", false, "自動では入れません")
}

func TestRollbackWithoutBackup(t *testing.T) {
	f := newFlow(t)
	f.write(f.self+".update-pending", fmt.Append(nil, RollbackAttempts), 0o644)
	f.expect("start", false, "控えが無い")
	f.installed("v1.0.0")
	f.leftovers()
	f.expect("start", false, "")
}

func TestUpdateRefused(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(f *flow)
		failure string
	}{
		"同じ版":          {func(f *flow) { f.release("v1.0.0") }, ""},
		"古い版":          {func(f *flow) { f.release("v0.9.0") }, ""},
		"古い版を新しいタグで":   {func(f *flow) { f.release("v0.9.0"); f.sign("v1.1.0", "v0.9.0", f.binary("v0.9.0")) }, "一致しない"},
		"署名された版とタグが違う": {func(f *flow) { f.release("v1.1.0"); f.sign("v1.2.0", "v1.1.0", f.binary("v1.1.0")) }, "一致しない"},
		"別の鍵の署名": {func(f *flow) {
			f.release("v1.1.0")
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			sums, _ := os.ReadFile(filepath.Join(f.site, "checksums.txt"))
			f.put("checksums.txt.sig", ed25519.Sign(other, sums))
		}, "署名を検証できません"},
		"署名が無い": {func(f *flow) {
			f.release("v1.1.0")
			os.Remove(filepath.Join(f.site, "checksums.txt.sig"))
		}, "404"},
		"中身の差し替え": {func(f *flow) { f.release("v1.1.0"); f.put(AssetName(), f.binary("v1.1.1")) }, "SHA-256"},
		"途中で切れた":  {func(f *flow) { f.release("v1.1.0"); f.put(AssetName(), f.binary("v1.1.0")[:1<<20]) }, "SHA-256"},
		"版の名乗りが違う": {func(f *flow) {
			f.put(AssetName(), f.binary("v1.0.5"))
			f.sign("v1.1.0", "v1.1.0", f.binary("v1.0.5"))
		}, "版が一致しません"},
		"起動できない": {func(f *flow) {
			f.put(AssetName(), []byte("broken"))
			f.sign("v1.1.0", "v1.1.0", []byte("broken"))
		}, "起動できない"},
		"許可していないURL": {func(f *flow) { f.release("v1.1.0"); f.latest("v1.1.0", "https://example.com/") }, "許可していないURL"},
		"許可していない転送先": {func(f *flow) {
			f.release("v1.1.0")
			f.put("moved", f.binary("v1.1.0"))
			f.put(AssetName()+".redirect", []byte("http://github.com/moved"))
		}, "許可していない転送先"},
		"転送が終わらない": {func(f *flow) {
			f.release("v1.1.0")
			f.put(AssetName()+".redirect", []byte("https://github.com/"+AssetName()))
		}, "許可していない転送先"},
		"ファイルの無いリリース": {func(f *flow) { f.put("latest", []byte(`{"tag_name":"v1.1.0"}`)) }, "必要なファイルがありません"},
		"リリースが無い":     {func(f *flow) {}, "404"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlow(t)
			c.prepare(f)
			f.expect("apply", false, c.failure)
			f.installed("v1.0.0")
			f.leftovers()
		})
	}
}

func TestUpdateFollowsAllowedRedirect(t *testing.T) {
	f := newFlow(t)
	f.release("v1.1.0")
	f.put("moved", f.binary("v1.1.0"))
	f.put(AssetName()+".redirect", []byte("https://release-assets.githubusercontent.com/moved"))
	f.expect("apply", true, "")
	f.installed("v1.1.0")
}

func TestUpdateReplacesStaleBackup(t *testing.T) {
	f := newFlow(t)
	f.write(f.self+".old", []byte("stale"), 0o755)
	f.release("v1.1.0")
	f.expect("apply", true, "")
	f.installed("v1.1.0")
	if data, err := os.ReadFile(f.self + ".old"); err != nil || !bytes.Equal(data, f.binary("v1.0.0")) {
		t.Fatalf("控えが、置き換える前の版ではありません: %v", err)
	}
}
