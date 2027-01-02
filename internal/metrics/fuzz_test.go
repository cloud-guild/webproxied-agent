package metrics

import (
	"testing"
	"time"
)

func FuzzCountLine(f *testing.F) {
	for _, s := range []string{
		"", "[", "] ", "] \"", `192.0.2.4 - - [10/Oct/2026:13:55:36 +0900] "GET /a?b HTTP/1.1" 200 1 "-" "curl"`, `x - - [t] "\`, `2026/12/07 10:00:00 [error] 1#1: *5 a, client: 192.0.2.4, server: x, request: "GET / HTTP/1.1"`,
		"[a] [core:error] [pid 1] [client [::1]:80] x", "[client [", "sshd: Failed password for a from ::1", "PHP Fatal error: '", "?a=b", "0x", "a-1 MY-1",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		c := New()
		c.SetLogExclude([]string{"curl"}, []string{"192.0.2.0/24", "::1"})
		for software, kinds := range countKinds {
			for _, kind := range kinds {
				l := &logFile{software: software, kind: kind, exclude: c.exclude, budget: time.Hour}
				l.countLine(line)
				l.countsJSON()
				l.patternsJSON()
				l.requestsJSON()
				l.clientsJSON()
				l.userAgentsJSON()
			}
		}
		parseChronyTracking(line)
		ParseSystemctlShow(line)
		a := &accessLogs{files: map[string]*logFile{}}
		a.accessLog(time.Now())
	})
}
