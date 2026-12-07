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
