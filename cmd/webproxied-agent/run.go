package main

import (
	"context"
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
	"github.com/cloud-guild/webproxied-agent/internal/inventory"
	"github.com/cloud-guild/webproxied-agent/internal/metrics"
	"github.com/cloud-guild/webproxied-agent/internal/osupdate"
	"github.com/cloud-guild/webproxied-agent/internal/update"
)

var (
	maxFirstDelay = 10 * time.Second
	nextWait      = (*sender).wait
)

// run は、決めた間隔で送り続ける（systemdのサービスとして動かす）。
func run(path string) int {
	// 更新した版が、続けて送信に失敗していたら、元の版へ戻す
	if rolledBack, err := update.CheckRollback(version); err != nil {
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

	// 多数のサーバーが同時に送らないよう、最初の送信を少しずらす
	timer := time.NewTimer(time.Duration(rand.Int64N(int64(maxFirstDelay))))
	updates := newUpdateCheck(cfg.AutoUpdate)
	if !cfg.AutoUpdate {
		log.Print("設定ファイルで自動更新を止めているため、新しい版を確かめません（WebProxiedの画面で依頼されても、更新しません）")
	}

	s := newSender(c, cfg.Interval)
	// EC2 のインスタンスの情報は、別の goroutine で、起動の直後と6時間ごとに読む（最初の送信は待たない。読めるまでは送らない）
	go s.cloud.Run(ctx)

	for {
		if !s.pause(ctx, timer) {
			log.Print("終了します")
			return 0
		}

		updateRequest := ""
		if res, err := s.send(ctx); err != nil {
			log.Printf("送れませんでした: %v", err)
		} else {
			if res.AutoUpdate != nil {
				// アプリの画面で自動更新をオフにしたら、それに従う（設定ファイルでオフにしていれば、オフのまま）
				updates.app = *res.AutoUpdate
			}
			updateRequest = res.UpdateRequest
		}

		if updates.run(ctx, updateRequest) {
			return 0
		}

		timer.Reset(nextWait(s))
	}
}

const osUpdatePoll = 5 * time.Second

func (s *sender) pause(ctx context.Context, timer *time.Timer) bool {
	poll := time.NewTicker(osUpdatePoll)
	defer poll.Stop()

	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-poll.C:
			if s.failures == 0 && s.osUpdate.Active() && s.osUpdate.Changed(ctx) {
				timer.Stop()
				return true
			}
		}
	}
}

type sender struct {
	client    *client.Client
	metrics   *metrics.Collector
	inventory *inventory.Collector
	apps      *apps.Collector
	cloud     *cloud.Watcher
	osUpdate  *osupdate.Manager
	schedule  *inventorySchedule
	interval  time.Duration
	failures  int
	// 最初の応答を受けるまでは、サーバーの情報を送らない（読むアプリケーションのディレクトリは、応答で分かるため）
	responded bool
}

func newSender(c *client.Client, interval time.Duration) *sender {
	return &sender{
		client: c, metrics: metrics.New(), inventory: inventory.New(), apps: apps.New(), cloud: cloud.NewWatcher(),
		osUpdate: osupdate.New(), schedule: newInventorySchedule(), interval: interval,
	}
}

func (s *sender) send(ctx context.Context) (*client.Response, error) {
	rep := newReport(ctx, s.metrics, s.cloud)
	rep.OSUpdate = s.osUpdate.Report(ctx)
	if s.responded && s.schedule.attach(time.Now()) {
		inv := s.inventory.Collect(ctx)
		if list := s.apps.Collect(ctx); list != nil {
			inv.Applications = &list
		}
		rep.Inventory = &inv
	}

	res, err := s.client.Report(ctx, rep)
	if err != nil && rep.Inventory != nil && ctx.Err() == nil {
		// 大きなデータが原因で、毎回の送信まで失敗し続けないよう、サーバーの情報を付けずに、すぐ送り直す
		log.Printf("サーバーの情報を付けた送信に失敗しました（%v）。付けずに送り直します", err)
		rep.Inventory = nil
		if res, err = s.client.Report(ctx, rep); err == nil {
			s.schedule.failed(time.Now())
		}
	}
	if err != nil {
		s.failures++
		return nil, err
	}

	s.failures = 0
	s.responded = true
	update.ConfirmHealthy()
	s.metrics.Commit()
	upgraded := s.osUpdate.Sent()
	switch {
	case rep.Inventory == nil:
	case rep.Inventory.Applications != nil && apps.TimedOut(*rep.Inventory.Applications):
		// 時間切れで読めなかったディレクトリがあれば、間隔を延ばしながら送り直す
		s.schedule.failed(time.Now())
	default:
		s.schedule.sent(time.Now())
	}
	if upgraded {
		s.schedule.expedite()
	}
	s.apply(res)
	s.osUpdate.Handle(ctx, res.OSUpdate, res.OSUpdateAck)

	return res, nil
}

func (s *sender) apply(res *client.Response) {
	if res.InventoryDue {
		s.schedule.requested()
	}
	applyWatch(s.metrics, res)
	// 読むディレクトリが変わったら、次に送れるとき（前回から10分の後）に、サーバーの情報を送り直す
	if res.AppDirectories != nil && s.apps.SetDirectories(res.AppDirectories) {
		s.schedule.requested()
	}
	s.interval = nextInterval(s.interval, res.IntervalSeconds)
}

func (s *sender) wait() time.Duration {
	// 送れない間は、間隔を延ばす（最大10分）
	if s.failures == 0 {
		return s.interval
	}

	return min(s.interval*time.Duration(1<<min(s.failures, 4)), 10*time.Minute)
}

func nextInterval(current time.Duration, seconds int) time.Duration {
	if seconds < config.MinIntervalSeconds {
		return current
	}

	return time.Duration(min(seconds, config.MaxIntervalSeconds)) * time.Second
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
