package metrics

import (
	"net/netip"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxUserAgentRunes = 300

type Client struct {
	IP        string `json:"ip"`
	Count     uint64 `json:"count"`
	Status4xx uint64 `json:"status_4xx"`
	Status5xx uint64 `json:"status_5xx"`
}

type UserAgent struct {
	UserAgent string `json:"user_agent"`
	Count     uint64 `json:"count"`
}

type clientCounts struct {
	total, s4xx, s5xx uint64
}

type clientCounter map[netip.Addr]*clientCounts

func (c clientCounter) add(ip netip.Addr, status int) {
	n, ok := c[ip]
	if !ok {
		if len(c) >= maxPatternKeys {
			for k, v := range c {
				if v.total <= 1 {
					delete(c, k)
				}
			}
			if len(c) >= maxPatternKeys {
				return
			}
		}
		n = &clientCounts{}
		c[ip] = n
	}
	n.total++
	switch {
	case status >= 400 && status <= 499:
		n.s4xx++
	case status >= 500 && status <= 599:
		n.s5xx++
	}
}

func (l *logFile) countClient(line []byte, status int) {
	if ip, ok := clientIP(line); ok {
		if l.clients == nil {
			l.clients = clientCounter{}
		}
		l.clients.add(ip, status)
	}

	if ua, ok := userAgent(line); ok {
		if l.userAgents == nil {
			l.userAgents = counter{}
		}
		l.userAgents.add([]byte(cleanUserAgent(ua)))
	}
}

func cleanUserAgent(ua []byte) string {
	var b strings.Builder
	runes := 0
	for len(ua) > 0 && runes < maxUserAgentRunes {
		r, size := utf8.DecodeRune(ua)
		ua = ua[size:]
		if (r == utf8.RuneError && size <= 1) || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		runes++
	}

	s := strings.TrimSpace(b.String())
	if s == "" || s == "-" {
		return "-"
	}
	return s
}

func (l *logFile) clientsJSON() *[]Client {
	out := make([]Client, 0, min(len(l.clients), maxPatterns))
	for ip, n := range l.clients {
		out = append(out, Client{IP: ip.String(), Count: n.total, Status4xx: n.s4xx, Status5xx: n.s5xx})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].IP < out[j].IP
	})
	out = out[:min(len(out), maxPatterns)]

	return &out
}

func (l *logFile) userAgentsJSON() *[]UserAgent {
	out := []UserAgent{}
	for _, key := range l.userAgents.top(maxPatterns) {
		out = append(out, UserAgent{UserAgent: key, Count: l.userAgents[key]})
	}

	return &out
}
