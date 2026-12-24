package main

import "time"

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
