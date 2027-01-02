package main

import (
	"context"
	"log"
	"math/rand/v2"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/update"
)

// updateInterval は、新しい版を確かめる間隔。
const updateInterval = 24 * time.Hour

// maxUpdateRequest は、ログに残す依頼の値の長さの上限。
const maxUpdateRequest = 64

// updateCheck は、新しい版を、いつ確かめるか。
//   - 設定ファイルで自動更新を止めていれば（AUTO_UPDATE=false）、確かめない（画面の操作で、サーバーの管理者の設定を上書きしない）。
//   - 画面で「今すぐ更新する」と依頼されたら（応答の update_request が前回と違う値）、間隔によらず、すぐに1回だけ確かめる。
//     画面で自動更新をオフにしていても、明示的な依頼なので確かめる。扱った値は、再起動しても繰り返さないよう、ファイルにも控える。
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

func newUpdateCheck(local bool) *updateCheck {
	return &updateCheck{local: local, app: true, handled: update.HandledRequest(), last: time.Now().Add(-updateInterval + time.Duration(rand.Int64N(int64(time.Hour))))}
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

func (u *updateCheck) run(ctx context.Context, request string) (restart bool) {
	if request != "" && !u.local && request != u.handled {
		u.handled = request
		log.Printf("WebProxiedの画面で更新を依頼されましたが、設定ファイルで自動更新を止めているため、更新しません（依頼 %q）", short(request))
	}
	check, requested := u.due(time.Now(), request)
	if !check {
		return false
	}
	if requested {
		log.Printf("WebProxiedの画面で依頼されたため、新しい版を確かめます（依頼 %q）", short(request))
		if err := update.SaveRequest(request); err != nil {
			log.Printf("依頼を控えられないため、更新しません: %v", err)
			return false
		}
	}

	updated, err := update.Apply(ctx, update.HTTPClient(), version, requested)
	switch {
	case err != nil:
		log.Printf("自動更新しませんでした: %v", err)
	case updated:
		log.Print("新しい版へ更新しました。再起動します")
		return true
	case requested:
		log.Print("最新の版です")
	}

	return false
}

// short は、ログに残す依頼の値を、長さの上限で切る。
func short(s string) string {
	if len(s) > maxUpdateRequest {
		return s[:maxUpdateRequest] + "…"
	}
	return s
}

// manualUpdate は、今すぐ新しい版を確かめて更新する。
func manualUpdate() int {
	if err := update.CheckUser(); err != nil {
		log.Printf("更新しませんでした: %v", err)
		return 1
	}
	updated, err := update.Apply(context.Background(), update.HTTPClient(), version, true)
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
