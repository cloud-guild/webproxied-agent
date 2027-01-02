package metrics

import (
	"context"
	"encoding/binary"
	"math"
	"net"
	"testing"
	"time"
)

// encodeChronyFloat は、chronyd の小数を作る（chronyFloat の逆）。
func encodeChronyFloat(v float64) uint32 {
	if v == 0 {
		return 0
	}
	exp := int32(math.Floor(math.Log2(math.Abs(v)))) + 2
	coef := int32(math.Round(v * math.Pow(2, float64(25-exp))))

	return uint32(exp&0x7f)<<25 | uint32(coef)&(1<<25-1)
}

// fakeChronyd は、tracking に答える chronyd の代わりを動かし、その場所を返す。
func fakeChronyd(t *testing.T, refID uint32, leap uint16, correction float64) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })

	go func() {
		buf := make([]byte, 1024)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			// 応答より短い問い合わせ・tracking でない問い合わせには答えない（chronyd と同じ）
			if n < chronyTrackingLength || buf[0] != chronyVersion || binary.BigEndian.Uint16(buf[4:]) != chronyReqTracking {
				continue
			}
			reply := make([]byte, chronyTrackingLength)
			reply[0], reply[1] = chronyVersion, chronyPktReply
			binary.BigEndian.PutUint16(reply[4:], chronyReqTracking)
			binary.BigEndian.PutUint16(reply[6:], chronyRpyTracking)
			copy(reply[16:20], buf[8:12])
			binary.BigEndian.PutUint32(reply[chronyRefID:], refID)
			binary.BigEndian.PutUint16(reply[chronyLeapStatus:], leap)
			binary.BigEndian.PutUint32(reply[chronyCorrection:], encodeChronyFloat(correction))
			pc.WriteTo(reply, addr)
		}
	}()

	return pc.LocalAddr().String()
}

func TestChronyFloat(t *testing.T) {
	for _, v := range []float64{0, 0.00025, -0.0015, 1.5, -123.456, 1e-9} {
		if got := chronyFloat(encodeChronyFloat(v)); math.Abs(got-v) > math.Abs(v)*1e-6 {
			t.Errorf("%v: got %v", v, got)
		}
	}
}

func TestChronyTracking(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		refID      uint32
		leap       uint16
		correction float64
		synced     bool
		offset     float64
	}{
		{0xA9FEA97B, 0, 0.0015, true, -1.5},
		{0xA9FEA97B, 0, -0.00025, true, 0.25},
		// 同期していない・同期の元が無い・自分の時計
		{0xA9FEA97B, chronyLeapUnsynchronised, 0, false, 0},
		{0, 0, 0, false, 0},
		{chronyLocalRefID, 0, 0, false, 0},
	} {
		ts, err := chronyTracking(ctx, fakeChronyd(t, tt.refID, tt.leap, tt.correction))
		if err != nil || ts.Synced != tt.synced || *ts.OffsetMS != tt.offset || ts.Source != "chronyc" {
			t.Errorf("%+v: got %+v %v", tt, ts, err)
		}
	}

	// chronyd が動いていない・答えないとき
	old := chronyTimeout
	chronyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { chronyTimeout = old })
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer pc.Close()
	if _, err := chronyTracking(ctx, pc.LocalAddr().String()); err == nil {
		t.Fatal("答えないのに、読めたとする")
	}

	// 読めなければ timedatectl に切り替える
	c, _ := testCollector(t, map[string]string{"timedatectl show --property=NTPSynchronized --value": "yes\n"})
	c.ChronyAddrs = []string{pc.LocalAddr().String()}
	if ts := c.timeSync(ctx); ts == nil || !ts.Synced || ts.Source != "timedatectl" {
		t.Fatalf("got %+v", ts)
	}

	// 壊れた応答
	for _, reply := range [][]byte{nil, make([]byte, chronyTrackingLength)} {
		if _, err := parseChronyTracking(reply); err == nil {
			t.Errorf("読めない応答を読む: %v", reply)
		}
	}
}
