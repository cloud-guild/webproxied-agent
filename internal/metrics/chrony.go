package metrics

// chronyd の監視のポート（127.0.0.1:323/udp）に、tracking（chronyc tracking と同じもの）を直接問い合わせる。
//
// chronyc を実行しないのは、SELinux が enforcing の OS で、NoNewPrivileges=yes のユニットから chronyc（chronyc_t への切り替え）を
// 実行すると、毎回拒否されて audit.log に記録がたまるため。一般のユーザーの chronyc も、同じポートに問い合わせている。

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"time"
)

// chronyAddrs は、chronyd の監視のポート（既定で、ローカルの IPv4・IPv6 だけで受け付ける）。
var chronyAddrs = []string{"127.0.0.1:323", "[::1]:323"}

// chronyd の通信の形（chrony の candm.h）
const (
	chronyVersion     = 6
	chronyPktRequest  = 1
	chronyPktReply    = 2
	chronyReqTracking = 33
	chronyRpyTracking = 5
	chronySuccess     = 0
	// chronyReplyHeader は、応答の見出しの長さ。chronyTrackingLength は、tracking の応答の長さ。
	chronyReplyHeader    = 28
	chronyTrackingLength = chronyReplyHeader + 84
	// chronyd は、応答より短い問い合わせに答えない（反射の攻撃を防ぐため）。問い合わせを応答の長さまで埋める
	chronyRequestLength = chronyTrackingLength
	// 応答の中の位置
	chronyRefID      = chronyReplyHeader
	chronyLeapStatus = chronyReplyHeader + 26
	chronyCorrection = chronyReplyHeader + 40
	// chronyLeapUnsynchronised は、同期していない（LEAP_Unsynchronised）。
	chronyLeapUnsynchronised = 3
	// chronyLocalRefID は、自分の時計（local の指定。127.127.1.1）。
	chronyLocalRefID = 0x7F7F0101
)

var chronyTimeout = 2 * time.Second

var errChronyReply = errors.New("chronyd の応答を読めませんでした")

// chronyTracking は、chronyd に tracking を問い合わせ、時刻の同期の状態を返す。
func chronyTracking(ctx context.Context, addr string) (*TimeSync, error) {
	ctx, cancel := context.WithTimeout(ctx, chronyTimeout)
	defer cancel()

	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)

	req := make([]byte, chronyRequestLength)
	req[0], req[1] = chronyVersion, chronyPktRequest
	binary.BigEndian.PutUint16(req[4:], chronyReqTracking)
	rand.Read(req[8:12])
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}

	buf := make([]byte, 1024)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		reply := buf[:n]
		// ほかの問い合わせへの応答（番号が違う）は読み飛ばす
		if n >= chronyReplyHeader && string(reply[16:20]) != string(req[8:12]) {
			continue
		}

		return parseChronyTracking(reply)
	}
}

// parseChronyTracking は、tracking の応答を読む。
func parseChronyTracking(reply []byte) (*TimeSync, error) {
	if len(reply) < chronyCorrection+4 || reply[0] != chronyVersion || reply[1] != chronyPktReply ||
		binary.BigEndian.Uint16(reply[4:]) != chronyReqTracking || binary.BigEndian.Uint16(reply[6:]) != chronyRpyTracking ||
		binary.BigEndian.Uint16(reply[8:]) != chronySuccess {
		return nil, errChronyReply
	}

	refID := binary.BigEndian.Uint32(reply[chronyRefID:])
	leap := binary.BigEndian.Uint16(reply[chronyLeapStatus:])
	// current_correction は、時計を直す量（正なら遅れている）。ずれは、進んでいるとき正
	correction := chronyFloat(binary.BigEndian.Uint32(reply[chronyCorrection:]))
	ms := round(-correction * 1000)
	if ms == 0 {
		// -0 を 0 にする
		ms = 0
	}

	return &TimeSync{
		// 同期の元が無い（0）か、自分の時計なら、同期していない
		Synced:   leap != chronyLeapUnsynchronised && refID != 0 && refID != chronyLocalRefID,
		OffsetMS: &ms,
		// 送る値は、今までどおり chronyc（chronyc tracking と同じものを読む）
		Source: "chronyc",
	}, nil
}

// chronyFloat は、chronyd の小数（上の7ビットが指数、下の25ビットが係数。どちらも符号付き）を読む（UTI_FloatNetworkToHost）。
func chronyFloat(x uint32) float64 {
	const expBits, coefBits = 7, 25
	exp := int32(x >> coefBits)
	if exp >= 1<<(expBits-1) {
		exp -= 1 << expBits
	}
	coef := int32(x % (1 << coefBits))
	if coef >= 1<<(coefBits-1) {
		coef -= 1 << coefBits
	}

	return float64(coef) * math.Pow(2, float64(exp-coefBits))
}
