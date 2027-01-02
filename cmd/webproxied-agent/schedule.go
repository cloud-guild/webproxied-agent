package main

import "time"

// minInventoryInterval は、サーバーの情報（inventory）を送る間隔の下限（アプリが続けて求めても、大きなデータを送り続けない）。
const minInventoryInterval = 10 * time.Minute

// maxInventoryBackoff は、サーバーの情報を付けた送信に失敗し続けたときの、付け直すまでの間隔の上限。
const maxInventoryBackoff = 24 * time.Hour

// inventorySchedule は、サーバーの情報を、いつ送るか。起動後に最初の応答を受けた後の送信と、アプリが求めたとき（応答の inventory_due）、
// 読むアプリケーションのディレクトリが変わったとき、OSの更新が終わったとき（間隔の下限を待たない）に送る。
// 付けた送信に失敗したら（大きすぎる・時間切れなど）、付けずに送り直し、それが成功したら、付け直すまでの間隔を延ばす（10分・20分・40分…最大24時間）。
// 付けない送信も失敗したら（アプリにつながらないなど）、間隔は延ばさず、次の送信に付ける。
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

// failed は、付けた送信だけに失敗したとき（付けない送信は成功した）と、時間切れで読めなかったディレクトリがあるとき。
func (s *inventorySchedule) failed(now time.Time) {
	s.backoff = min(max(s.backoff*2, minInventoryInterval), maxInventoryBackoff)
	s.next = now.Add(s.backoff)
}

// requested は、アプリが求めたとき（応答の inventory_due）。
func (s *inventorySchedule) requested() {
	s.due = true
}

func (s *inventorySchedule) expedite() {
	s.due, s.next = true, time.Time{}
}
