package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestInventorySchedule(t *testing.T) {
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	s := newInventorySchedule()

	if !s.attach(now) {
		t.Fatal("起動後の最初の送信で送らない")
	}

	// 失敗するたびに、付け直すまでの間隔を延ばす（最大24時間）
	for i, want := range []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute} {
		s.failed(now)
		if s.attach(now.Add(want-time.Second)) || !s.attach(now.Add(want)) {
			t.Fatalf("%d回目の失敗: 間隔が %s ではない", i+1, want)
		}
	}
	for i := 0; i < 20; i++ {
		s.failed(now)
	}
	if s.backoff != maxInventoryBackoff {
		t.Fatalf("上限を超えて延ばす: %s", s.backoff)
	}

	// 送れたら、求められるまで送らない。求められても、10分は空ける
	s.sent(now)
	if s.attach(now.Add(time.Hour)) {
		t.Fatal("求められていないのに送る")
	}
	s.requested()
	if s.attach(now.Add(minInventoryInterval-time.Second)) || !s.attach(now.Add(minInventoryInterval)) {
		t.Fatal("続けて求められたときの間隔が違う")
	}
	s.failed(now)
	if s.backoff != minInventoryInterval {
		t.Fatalf("送れた後の失敗で、間隔を最初からにしない: %s", s.backoff)
	}

	s.expedite()
	if !s.attach(now) {
		t.Fatal("OSの更新の後に、間隔を待っている")
	}
	s.failed(now)
	if s.attach(now.Add(2*minInventoryInterval-time.Second)) || !s.attach(now.Add(2*minInventoryInterval)) {
		t.Fatalf("OSの更新の後の失敗で、間隔を延ばさない: %s", s.backoff)
	}
}

func TestUpdateCheck(t *testing.T) {
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

	// 依頼が無ければ、間隔ごとに確かめる
	u := &updateCheck{local: true, app: true, last: now}
	if check, _ := u.due(now.Add(updateInterval-time.Second), ""); check {
		t.Fatal("間隔より前に確かめた")
	}
	if check, requested := u.due(now.Add(updateInterval), ""); !check || requested {
		t.Fatal("間隔ごとに確かめない")
	}

	// 依頼があれば、間隔によらず、すぐに1回だけ確かめる
	now = now.Add(updateInterval + time.Minute)
	if check, requested := u.due(now, "20261130T090512-3f9a"); !check || !requested {
		t.Fatal("依頼で確かめない")
	}
	if check, _ := u.due(now.Add(time.Minute), "20261130T090512-3f9a"); check {
		t.Fatal("同じ依頼で、もう一度確かめた")
	}
	// 依頼の後は、通常の間隔を数え直す
	if check, _ := u.due(now.Add(updateInterval-time.Second), "20261130T090512-3f9a"); check {
		t.Fatal("依頼の直後に、間隔の確認もした")
	}
	// 違う値の依頼は、また確かめる
	if check, requested := u.due(now.Add(2*time.Minute), "20261130T100000-aaaa"); !check || !requested {
		t.Fatal("新しい依頼で確かめない")
	}

	// 画面で自動更新をオフにしていても、依頼があれば確かめる（間隔ごとには確かめない）
	off := &updateCheck{local: true, app: false, last: now.Add(-48 * time.Hour)}
	if check, _ := off.due(now, ""); check {
		t.Fatal("画面でオフなのに、間隔で確かめた")
	}
	if check, requested := off.due(now, "req-1"); !check || !requested {
		t.Fatal("画面でオフのとき、依頼で確かめない")
	}

	// 設定ファイルで止めていれば、依頼があっても確かめない
	local := &updateCheck{local: false, app: true, last: now.Add(-48 * time.Hour)}
	for _, req := range []string{"", "req-1", "req-2"} {
		if check, _ := local.due(now, req); check {
			t.Fatalf("設定ファイルで止めているのに確かめた（依頼 %q）", req)
		}
	}
}

func TestUpdateRequestAfterRestart(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(self + ".update-requested") })
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if u := newUpdateCheck(true); u.run(canceled, "req-1") {
		t.Fatal("取得できないのに、更新した")
	}
	restarted := newUpdateCheck(true)
	if check, _ := restarted.due(time.Now(), "req-1"); check {
		t.Fatal("再起動の後に、同じ依頼でもう一度確かめた")
	}
	if check, requested := restarted.due(time.Now(), "req-2"); !check || !requested {
		t.Fatal("再起動の後に、新しい依頼で確かめない")
	}
}

func TestShort(t *testing.T) {
	if short("abc") != "abc" {
		t.Fatal("短い値を変えた")
	}
	long := strings.Repeat("x", maxUpdateRequest+10)
	if got := short(long); got != strings.Repeat("x", maxUpdateRequest)+"…" {
		t.Fatalf("長い値を切らない: %q", got)
	}
}

func TestNextInterval(t *testing.T) {
	for seconds, want := range map[int]time.Duration{
		-1: time.Minute, 0: time.Minute, 29: time.Minute, 30: 30 * time.Second, 300: 5 * time.Minute, 10_000_000_000: 24 * time.Hour,
	} {
		if got := nextInterval(time.Minute, seconds); got != want {
			t.Errorf("%d: %s（期待 %s）", seconds, got, want)
		}
	}
}
