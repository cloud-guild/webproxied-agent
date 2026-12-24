// webproxied-agent は、WebProxiedのエージェント。サーバーの情報を集め、アプリへHTTPSで送る（読み取りだけを行う）。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/apps"
	"github.com/cloud-guild/webproxied-agent/internal/client"
	"github.com/cloud-guild/webproxied-agent/internal/cloud"
	"github.com/cloud-guild/webproxied-agent/internal/config"
	"github.com/cloud-guild/webproxied-agent/internal/host"
	"github.com/cloud-guild/webproxied-agent/internal/inventory"
	"github.com/cloud-guild/webproxied-agent/internal/metrics"
	"github.com/cloud-guild/webproxied-agent/internal/update"
)

// version は、ビルド時に埋め込む（`-ldflags "-X main.version=v1.2.3"`）。
var version = "dev"

// updateInterval は、新しい版を確かめる間隔。
const updateInterval = 24 * time.Hour

// minInventoryInterval は、サーバーの情報（inventory）を送る間隔の下限（アプリが続けて求めても、大きなデータを送り続けない）。
const minInventoryInterval = 10 * time.Minute

// maxInventoryBackoff は、サーバーの情報を付けた送信に失敗し続けたときの、付け直すまでの間隔の上限。
const maxInventoryBackoff = 24 * time.Hour

// inventorySchedule は、サーバーの情報を、いつ送るか。起動後に最初の応答を受けた後の送信と、アプリが求めたとき（応答の inventory_due）、
// 読むアプリケーションのディレクトリが変わったときに送る。
// 付けた送信に失敗したら（大きすぎる・時間切れなど）、付けずに送り直し、付け直すまでの間隔を延ばす（10分・20分・40分…最大24時間）。
type inventorySchedule struct {
	due     bool
	next    time.Time
	backoff time.Duration
}

func newInventorySchedule() *inventorySchedule {
	return &inventorySchedule{due: true}
}

// attach は、次の送信に付けるか。
func (s *inventorySchedule) attach(now time.Time) bool {
	return s.due && !now.Before(s.next)
}

// sent は、付けた送信に成功したとき。
func (s *inventorySchedule) sent(now time.Time) {
	s.due, s.backoff, s.next = false, 0, now.Add(minInventoryInterval)
}

// failed は、付けた送信に失敗したとき。
func (s *inventorySchedule) failed(now time.Time) {
	s.backoff = min(max(s.backoff*2, minInventoryInterval), maxInventoryBackoff)
	s.next = now.Add(s.backoff)
}

// requested は、アプリが求めたとき（応答の inventory_due）。
func (s *inventorySchedule) requested() {
	s.due = true
}

// maxUpdateRequest は、ログに残す依頼の値の長さの上限。
const maxUpdateRequest = 64

// updateCheck は、新しい版を、いつ確かめるか。
//   - 設定ファイルで自動更新を止めていれば（AUTO_UPDATE=false）、確かめない（画面の操作で、サーバーの管理者の設定を上書きしない）。
//   - 画面で「今すぐ更新する」と依頼されたら（応答の update_request が前回と違う値）、間隔によらず、すぐに1回だけ確かめる。
//     画面で自動更新をオフにしていても、明示的な依頼なので確かめる。扱った値は、プロセスのメモリに覚える。
//   - それ以外は、画面で自動更新をオフにしていなければ、updateInterval ごとに確かめる。
type updateCheck struct {
	// local は、設定ファイルの AUTO_UPDATE。
	local bool
	// app は、アプリの応答の auto_update（応答に無ければ、今のまま）。
	app bool
	// last は、最後に確かめた時刻。
	last time.Time
	// handled は、扱った update_request の値。
	handled string
}

// due は、今確かめるか（requested は、画面の依頼によるものか）。確かめるなら、時刻と依頼の値を覚える。
func (u *updateCheck) due(now time.Time, request string) (check, requested bool) {
	if !u.local {
		return false, false
	}
	if request != "" && request != u.handled {
		u.handled, u.last = request, now
		return true, true
	}
	if u.app && now.Sub(u.last) >= updateInterval {
		u.last = now
		return true, false
	}
	return false, false
}

// Report は、アプリへ送るデータ。
type Report struct {
	AgentVersion string           `json:"agent_version"`
	SentAt       time.Time        `json:"sent_at"`
	Host         host.Info        `json:"host"`
	Metrics      *metrics.Metrics `json:"metrics,omitempty"`
	// Inventory は、起動後に最初の応答を受けた後の送信と、アプリが求めたとき（応答の inventory_due）だけ送る。
	Inventory *inventory.Inventory `json:"inventory,omitempty"`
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
	res, err := c.Report(ctx, newReport(ctx, mc, cw))
	if err != nil {
		log.Printf("送れませんでした: %v", err)
		return 1
	}

	log.Printf("送りました（サーバーID: %d）", res.ServerID)
	return 0
}

// run は、決めた間隔で送り続ける（systemdのサービスとして動かす）。
func run(path string) int {
	// 更新した版が、続けて送信に失敗していたら、元の版へ戻す
	if rolledBack, err := update.CheckRollback(); err != nil {
		log.Printf("元の版へ戻せませんでした: %v", err)
	} else if rolledBack {
		log.Print("更新した版が送信に成功しないため、元の版へ戻しました。再起動します")
		return 1
	}

	cfg, c, ok := load(path)
	if !ok {
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("webproxied-agent %s を起動しました（%s へ、%s ごとに送ります）", version, cfg.APIURL, cfg.Interval)

	interval := cfg.Interval
	// 多数のサーバーが同時に送らないよう、最初の送信を少しずらす
	timer := time.NewTimer(time.Duration(rand.Int64N(int64(10 * time.Second))))
	updates := &updateCheck{local: cfg.AutoUpdate, app: true, last: time.Now().Add(-updateInterval + time.Duration(rand.Int64N(int64(time.Hour))))}
	if !cfg.AutoUpdate {
		log.Print("設定ファイルで自動更新を止めているため、新しい版を確かめません（WebProxiedの画面で依頼されても、更新しません）")
	}
	failures := 0

	mc := metrics.New()
	ic := inventory.New()
	ac := apps.New()
	schedule := newInventorySchedule()
	// EC2 のインスタンスの情報は、別の goroutine で、起動の直後と6時間ごとに読む（最初の送信は待たない。読めるまでは送らない）
	cw := cloud.NewWatcher()
	go cw.Run(ctx)
	// 最初の応答を受けるまでは、サーバーの情報を送らない（読むアプリケーションのディレクトリは、応答で分かるため）
	responded := false

	for {
		select {
		case <-ctx.Done():
			log.Print("終了します")
			return 0
		case <-timer.C:
		}

		rep := newReport(ctx, mc, cw)
		if responded && schedule.attach(time.Now()) {
			inv := ic.Collect(ctx)
			if list := ac.Collect(ctx); list != nil {
				inv.Applications = &list
			}
			rep.Inventory = &inv
		}

		res, err := c.Report(ctx, rep)
		updateRequest := ""
		if err != nil && rep.Inventory != nil && ctx.Err() == nil {
			// 大きなデータが原因で、毎回の送信まで失敗し続けないよう、サーバーの情報を付けずに、すぐ送り直す
			log.Printf("サーバーの情報を付けた送信に失敗しました（%v）。付けずに送り直します", err)
			schedule.failed(time.Now())
			rep.Inventory = nil
			res, err = c.Report(ctx, rep)
		}

		switch {
		case err == nil:
			failures = 0
			responded = true
			update.ConfirmHealthy()
			mc.Commit()
			switch {
			case rep.Inventory == nil:
			case rep.Inventory.Applications != nil && apps.TimedOut(*rep.Inventory.Applications):
				// 時間切れで読めなかったディレクトリがあれば、間隔を延ばしながら送り直す
				schedule.failed(time.Now())
			default:
				schedule.sent(time.Now())
			}
			if res.InventoryDue {
				schedule.requested()
			}
			applyWatch(mc, res)
			// 読むディレクトリが変わったら、次に送れるとき（前回から10分の後）に、サーバーの情報を送り直す
			if res.AppDirectories != nil && ac.SetDirectories(res.AppDirectories) {
				schedule.requested()
			}
			interval = nextInterval(interval, res.IntervalSeconds)
			if res.AutoUpdate != nil {
				// アプリの画面で自動更新をオフにしたら、それに従う（設定ファイルでオフにしていれば、オフのまま）
				updates.app = *res.AutoUpdate
			}
			updateRequest = res.UpdateRequest
		default:
			log.Printf("送れませんでした: %v", err)
			failures++
		}

		if updateRequest != "" && !cfg.AutoUpdate && updateRequest != updates.handled {
			updates.handled = updateRequest
			log.Printf("WebProxiedの画面で更新を依頼されましたが、設定ファイルで自動更新を止めているため、更新しません（依頼 %q）", short(updateRequest))
		}
		if check, requested := updates.due(time.Now(), updateRequest); check {
			if requested {
				log.Printf("WebProxiedの画面で依頼されたため、新しい版を確かめます（依頼 %q）", short(updateRequest))
			}
			updated, err := update.Apply(ctx, update.HTTPClient(), version)
			switch {
			case err != nil:
				log.Printf("自動更新しませんでした: %v", err)
			case updated:
				log.Print("新しい版へ更新しました。再起動します")
				return 0
			case requested:
				log.Print("最新の版です")
			}
		}

		// 送れない間は、間隔を延ばす（最大10分）
		wait := interval
		if failures > 0 {
			wait = min(interval*time.Duration(1<<min(failures, 4)), 10*time.Minute)
		}
		timer.Reset(wait)
	}
}

func nextInterval(current time.Duration, seconds int) time.Duration {
	if seconds < config.MinIntervalSeconds {
		return current
	}

	return time.Duration(min(seconds, config.MaxIntervalSeconds)) * time.Second
}

// short は、ログに残す依頼の値を、長さの上限で切る。
func short(s string) string {
	if len(s) > maxUpdateRequest {
		return s[:maxUpdateRequest] + "…"
	}
	return s
}

// applyWatch は、アプリが指定した、監視するサービスとログを反映する（応答に無ければ、今の指定のまま）。
func applyWatch(mc *metrics.Collector, res *client.Response) {
	if res.WatchServices != nil {
		mc.SetWatchServices(res.WatchServices)
	}
	if res.Logs != nil {
		// logs を知るアプリは、こちらを使う（件数は metrics.logs で、ログごとに送る）
		specs := make([]metrics.LogSpec, 0, len(res.Logs))
		for _, l := range res.Logs {
			specs = append(specs, metrics.LogSpec{Path: l.Path, Software: l.Software, Kind: l.Kind, Format: l.Format})
		}
		mc.SetLogs(specs)
	} else if res.AccessLogs != nil {
		specs := make([]metrics.AccessLogSpec, 0, len(res.AccessLogs))
		for _, l := range res.AccessLogs {
			specs = append(specs, metrics.AccessLogSpec{Path: l.Path, Format: l.Format})
		}
		mc.SetAccessLogs(specs)
	}
	if userAgents, ips, ok := res.ExcludeRules(); ok {
		mc.SetLogExclude(userAgents, ips)
	}
}

// manualUpdate は、今すぐ新しい版を確かめて更新する。
func manualUpdate() int {
	updated, err := update.Apply(context.Background(), update.HTTPClient(), version)
	switch {
	case err != nil:
		log.Printf("更新しませんでした: %v", err)
		return 1
	case updated:
		log.Print("新しい版へ更新しました。`systemctl restart webproxied-agent` で再起動してください")
	default:
		log.Print("最新の版です")
	}

	return 0
}
