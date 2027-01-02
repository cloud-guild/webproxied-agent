package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloud-guild/webproxied-agent/internal/client"
	"github.com/cloud-guild/webproxied-agent/internal/metrics"
)

// logs があれば access_logs より先に使い（metrics.logs で送る）、無ければ access_logs を使う（metrics.access_log で送る）
func TestApplyWatchLogs(t *testing.T) {
	dir := t.TempDir()
	old := metrics.AccessLogDir
	metrics.AccessLogDir = dir + "/"
	t.Cleanup(func() { metrics.AccessLogDir = old })
	path := filepath.Join(dir, "access.log")
	os.WriteFile(path, nil, 0o644)

	mc := metrics.New()
	applyWatch(mc, &client.Response{
		Logs:       []client.Log{{Path: path, Software: "nginx", Kind: "access", Format: "combined"}},
		AccessLogs: []client.AccessLog{{Path: path, Format: "combined"}},
	})
	if m := mc.Collect(t.Context()); len(m.Logs) != 1 || m.AccessLog != nil {
		t.Fatalf("logs を使う: %+v %+v", m.Logs, m.AccessLog)
	}

	// 応答に無ければ、今の指定のまま
	applyWatch(mc, &client.Response{})
	if m := mc.Collect(t.Context()); len(m.Logs) != 1 {
		t.Fatalf("今の指定のまま: %+v", m.Logs)
	}

	// logs の無い応答（古いアプリ）なら、access_logs を使う
	applyWatch(mc, &client.Response{AccessLogs: []client.AccessLog{{Path: path, Format: "combined"}}})
	if m := mc.Collect(t.Context()); m.Logs != nil || m.AccessLog == nil {
		t.Fatalf("access_logs を使う: %+v %+v", m.Logs, m.AccessLog)
	}
}

// log_exclude があれば条件を変え、無ければ今の条件のまま
func TestApplyWatchLogExclude(t *testing.T) {
	dir := t.TempDir()
	old := metrics.AccessLogDir
	metrics.AccessLogDir = dir + "/"
	t.Cleanup(func() { metrics.AccessLogDir = old })
	path := filepath.Join(dir, "access.log")
	os.WriteFile(path, nil, 0o644)
	line := `203.0.113.3 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10 "-" "WebProxied-SiteVerification/1.0"` + "\n"
	total := func(mc *metrics.Collector) uint64 {
		f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		f.WriteString(line)
		f.Close()
		m := mc.Collect(t.Context())
		mc.Commit()
		return m.Logs[0].Counts.(metrics.AccessCounts).Total
	}

	mc := metrics.New()
	applyWatch(mc, &client.Response{
		Logs:       []client.Log{{Path: path, Software: "nginx", Kind: "access", Format: "combined"}},
		LogExclude: []byte(`{"user_agents": ["webproxied"], "ips": ["203.0.113.0/24"]}`),
	})
	if n := total(mc); n != 0 {
		t.Fatalf("除く: %d", n)
	}
	applyWatch(mc, &client.Response{})
	if n := total(mc); n != 0 {
		t.Fatalf("今の条件のまま: %d", n)
	}
	applyWatch(mc, &client.Response{LogExclude: []byte(`{"user_agents": [], "ips": []}`)})
	if n := total(mc); n != 1 {
		t.Fatalf("空なら除かない: %d", n)
	}
}
