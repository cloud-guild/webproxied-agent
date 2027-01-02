package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const mainEnv = "AGENT_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(mainEnv) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func writeConfig(t *testing.T, url, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.conf")
	if err := os.WriteFile(path, []byte("API_URL="+url+"\nTOKEN="+token+"\nAUTO_UPDATE=false\nALLOW_INSECURE_HTTP=true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appServer(t *testing.T, token string, received func(body map[string]json.RawMessage)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/v1/report" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received(body)
		io.WriteString(w, `{"server_id":7,"interval_seconds":30,"auto_update":false}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func shortenFirstDelay(t *testing.T) {
	t.Helper()
	before := maxFirstDelay
	maxFirstDelay = time.Millisecond
	t.Cleanup(func() { maxFirstDelay = before })
}

func runUntilStopped(t *testing.T, path string) int {
	t.Helper()
	done := make(chan int, 1)
	go func() { done <- run(path) }()
	select {
	case code := <-done:
		return code
	case <-time.After(30 * time.Second):
		t.Fatal("終わらない")
		return -1
	}
}

func TestRunSendsAndStops(t *testing.T) {
	shortenFirstDelay(t)
	var reports atomic.Int32
	srv := appServer(t, "token-1", func(body map[string]json.RawMessage) {
		for _, key := range []string{"agent_version", "sent_at", "host", "metrics", "os_update"} {
			if _, ok := body[key]; !ok {
				t.Errorf("%s を送らない", key)
			}
		}
		if _, ok := body["inventory"]; ok {
			t.Error("最初の送信で、サーバーの情報を送った")
		}
		reports.Add(1)
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
	})
	if code := runUntilStopped(t, writeConfig(t, srv.URL, "token-1")); code != 0 {
		t.Fatalf("終了コード %d", code)
	}
	if reports.Load() != 1 {
		t.Fatalf("送信 %d 回", reports.Load())
	}
}

func TestRunKeepsGoingAfterFailure(t *testing.T) {
	shortenFirstDelay(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		time.AfterFunc(300*time.Millisecond, func() { syscall.Kill(os.Getpid(), syscall.SIGTERM) })
	}))
	defer srv.Close()
	started := time.Now()
	if code := runUntilStopped(t, writeConfig(t, srv.URL, "token-1")); code != 0 {
		t.Fatalf("終了コード %d", code)
	}
	if requests.Load() != 1 || time.Since(started) < 300*time.Millisecond {
		t.Fatalf("送信 %d 回・%s で終わった", requests.Load(), time.Since(started))
	}
}

func TestRunWithoutConfig(t *testing.T) {
	if code := run(filepath.Join(t.TempDir(), "none.conf")); code != 1 {
		t.Fatalf("終了コード %d", code)
	}
	if code := once(filepath.Join(t.TempDir(), "none.conf")); code != 1 {
		t.Fatalf("終了コード %d", code)
	}
}

func TestOnce(t *testing.T) {
	var reports atomic.Int32
	srv := appServer(t, "token-1", func(map[string]json.RawMessage) { reports.Add(1) })
	if code := once(writeConfig(t, srv.URL, "token-1")); code != 0 || reports.Load() != 1 {
		t.Fatalf("終了コード %d・送信 %d 回", code, reports.Load())
	}
	if code := once(writeConfig(t, srv.URL, "token-2")); code != 1 || reports.Load() != 1 {
		t.Fatalf("無効なトークン: 終了コード %d・送信 %d 回", code, reports.Load())
	}
}

func agentCopy(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "webproxied-agent")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runAgent(t *testing.T, path string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), path, args...)
	cmd.Env = append(os.Environ(), mainEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func TestCommands(t *testing.T) {
	path := agentCopy(t)
	for _, c := range []struct {
		args []string
		code int
		out  string
	}{
		{nil, 2, "使い方"},
		{[]string{"unknown"}, 2, "使い方"},
		{[]string{"version"}, 0, version + "\n"},
		{[]string{"run", "-config", filepath.Join(t.TempDir(), "none.conf")}, 1, "設定を読めませんでした"},
	} {
		if code, out := runAgent(t, path, c.args...); code != c.code || !strings.Contains(out, c.out) {
			t.Errorf("%v: 終了コード %d・%q", c.args, code, out)
		}
	}
}

func TestRunRollsBack(t *testing.T) {
	path := agentCopy(t)
	for suffix, text := range map[string]string{".old": "前の版", ".update-pending": "3"} {
		if err := os.WriteFile(path+suffix, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	code, out := runAgent(t, path, "run", "-config", filepath.Join(t.TempDir(), "none.conf"))
	if code != 1 || !strings.Contains(out, "元の版へ戻しました") {
		t.Fatalf("終了コード %d・%q", code, out)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "前の版" {
		t.Fatalf("戻っていない（%d バイト、%v）", len(got), err)
	}
}
