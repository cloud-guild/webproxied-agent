package metrics

import (
	"context"
	"strings"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

// TimeSync は、時刻の同期の状態。
type TimeSync struct {
	Synced bool `json:"synced"`
	// OffsetMS は、NTPの時刻とのずれ（ミリ秒。正なら進んでいる）。chronyd に問い合わせられたときだけ。
	OffsetMS *float64 `json:"offset_ms"`
	// Source は、調べた先（chronyc: chronyd に chronyc tracking と同じものを問い合わせた、timedatectl）。
	Source string `json:"source"`
}

var shortOptions = command.Options{Timeout: 5 * time.Second, Limit: 64 << 10}

// timeSync は、chronyd（ずれも分かる）、なければ timedatectl で、時刻の同期を調べる。
func (c *Collector) timeSync(ctx context.Context) *TimeSync {
	for _, addr := range c.ChronyAddrs {
		if t, err := chronyTracking(ctx, addr); err == nil {
			return t
		}
	}

	if _, err := c.LookPath("timedatectl"); err == nil {
		if out, err := c.Run(ctx, shortOptions, "timedatectl", "show", "--property=NTPSynchronized", "--value"); err == nil {
			switch strings.TrimSpace(string(out)) {
			case "yes":
				return &TimeSync{Synced: true, Source: "timedatectl"}
			case "no":
				return &TimeSync{Synced: false, Source: "timedatectl"}
			}
		}
		// show の無い古いsystemd
		if out, err := c.Run(ctx, shortOptions, "timedatectl", "status"); err == nil {
			if synced, ok := ParseTimedatectlStatus(out); ok {
				return &TimeSync{Synced: synced, Source: "timedatectl"}
			}
		}
	}

	return nil
}

// ParseTimedatectlStatus は、timedatectl status の出力から、同期しているかを読む。
func ParseTimedatectlStatus(out []byte) (bool, bool) {
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "System clock synchronized", "NTP synchronized":
			return strings.TrimSpace(value) == "yes", true
		}
	}

	return false, false
}
