// webproxied-agent は、WebProxiedのエージェント。サーバーの情報を集め、アプリへHTTPSで送る（読み取りだけを行い、OSの更新は、有効にしたサーバーだけで、root の固定のスクリプトへ依頼を渡す）。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/client"
	"github.com/cloud-guild/webproxied-agent/internal/cloud"
	"github.com/cloud-guild/webproxied-agent/internal/config"
	"github.com/cloud-guild/webproxied-agent/internal/host"
	"github.com/cloud-guild/webproxied-agent/internal/inventory"
	"github.com/cloud-guild/webproxied-agent/internal/metrics"
	"github.com/cloud-guild/webproxied-agent/internal/osupdate"
)

// version は、ビルド時に埋め込む（`-ldflags "-X main.version=v1.2.3"`）。
var version = "dev"

// Report は、アプリへ送るデータ。
type Report struct {
	AgentVersion string           `json:"agent_version"`
	SentAt       time.Time        `json:"sent_at"`
	Host         host.Info        `json:"host"`
	Metrics      *metrics.Metrics `json:"metrics,omitempty"`
	// Inventory は、起動後に最初の応答を受けた後の送信と、アプリが求めたとき（応答の inventory_due）だけ送る。
	Inventory *inventory.Inventory `json:"inventory,omitempty"`
	OSUpdate  *osupdate.Report     `json:"os_update"`
}

func main() {
	log.SetFlags(0)

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	configPath := flags.String("config", config.DefaultPath, "設定ファイル")
	_ = flags.Parse(os.Args[2:])

	switch os.Args[1] {
	case "version":
		fmt.Println(version)
	case "run":
		os.Exit(run(*configPath))
	case "once":
		os.Exit(once(*configPath))
	case "update":
		os.Exit(manualUpdate())
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "使い方: webproxied-agent run|once|update|version [-config /etc/webproxied-agent/agent.conf]")
}

func load(path string) (*config.Config, *client.Client, bool) {
	cfg, err := config.Load(path)
	if err != nil {
		log.Printf("設定を読めませんでした: %v", err)
		return nil, nil, false
	}

	return cfg, client.New(cfg.APIURL, cfg.Token, "webproxied-agent/"+version), true
}

// newReport は、送るデータを作る。EC2 のインスタンスの情報は、毎回は読まず、cw が覚えている値を使う（読めていなければ送らない）。
func newReport(ctx context.Context, mc *metrics.Collector, cw *cloud.Watcher) Report {
	h := host.Collect()
	h.Cloud = cw.Current()
	return Report{AgentVersion: version, SentAt: time.Now().UTC(), Host: h, Metrics: mc.Collect(ctx)}
}

// once は、1回だけ送る（導入の直後の確認）。
func once(path string) int {
	_, c, ok := load(path)
	if !ok {
		return 1
	}

	ctx := context.Background()
	mc := metrics.New()
	// EC2 のインスタンスの情報を読む（EC2 でなければ、すぐに・長くても数秒で失敗し、送らない）
	cw := cloud.NewWatcher()
	_ = cw.Refresh(ctx)
	// CPUの使用率を出せるよう、少し間を空けてから集める
	time.Sleep(time.Second)
	rep := newReport(ctx, mc, cw)
	rep.OSUpdate = osupdate.New().Report(ctx)
	res, err := c.Report(ctx, rep)
	if err != nil {
		log.Printf("送れませんでした: %v", err)
		return 1
	}

	log.Printf("送りました（サーバーID: %d）", res.ServerID)
	return 0
}
