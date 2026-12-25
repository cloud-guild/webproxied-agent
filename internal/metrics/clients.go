package metrics

import (
	"encoding/json"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxUserAgentRunes    = 300
	maxClients           = 10000
	maxClientRequests    = 5
	maxClientUserAgents  = 3
	maxClientDetailBytes = 1 << 20
)

type Client struct {
	IP         string      `json:"ip"`
	Count      uint64      `json:"count"`
	Status4xx  uint64      `json:"status_4xx"`
	Status5xx  uint64      `json:"status_5xx"`
	Paths      []Request   `json:"paths"`
	UserAgents []UserAgent `json:"user_agents"`
}

type UserAgent struct {
	UserAgent string `json:"user_agent"`
	Count     uint64 `json:"count"`
}

const (
	detailRequests = iota
	detailUserAgents
	numDetails
)

var (
	maxDetailKeys      = [numDetails]int{10000, 2000}
	maxDetailKeysPerIP = [numDetails]int{250, 50}
)

type clientCounts struct {
	total, s4xx, s5xx uint64
	details           [numDetails]counter
}

type clientCounter struct {
	byIP map[netip.Addr]*clientCounts
	keys [numDetails]int
}

type rankedClient struct {
	addr netip.Addr
	ip   string
	*clientCounts
}

func (c *clientCounter) add(ip netip.Addr, status int, request, agent string) {
	n, ok := c.byIP[ip]
	if !ok {
		if len(c.byIP) >= maxClients {
			c.halve()
		}
		if c.byIP == nil {
			c.byIP = map[netip.Addr]*clientCounts{}
		}
		n = &clientCounts{}
		c.byIP[ip] = n
	}
	n.total++
	switch {
	case status >= 400 && status <= 499:
		n.s4xx++
	case status >= 500 && status <= 599:
		n.s5xx++
	}
	c.addDetail(n, detailRequests, request)
	c.addDetail(n, detailUserAgents, agent)
}

func (c *clientCounter) addDetail(n *clientCounts, kind int, key string) {
	if key == "" {
		return
	}
	if _, ok := n.details[kind][key]; !ok {
		if len(n.details[kind]) >= maxDetailKeysPerIP[kind] {
			c.keys[kind] -= n.details[kind].halve()
		}
		if c.keys[kind] >= maxDetailKeys[kind] {
			c.sweep(kind)
		}
		if n.details[kind] == nil {
			n.details[kind] = counter{}
		}
		c.keys[kind]++
	}
	n.details[kind][key]++
}

func (c *clientCounter) sweep(kind int) {
	ranked := c.ranked()
	for _, r := range slices.Backward(ranked[min(len(ranked), maxPatterns):]) {
		if c.keys[kind] <= maxDetailKeys[kind]/2 {
			return
		}
		c.keys[kind] -= len(r.details[kind])
		r.details[kind] = nil
	}
}

func (c *clientCounter) halve() {
	ranked := c.ranked()
	for _, r := range ranked[len(ranked)/2:] {
		for kind, d := range r.details {
			c.keys[kind] -= len(d)
		}
		delete(c.byIP, r.addr)
	}
}

func (c *clientCounter) ranked() []rankedClient {
	out := make([]rankedClient, 0, len(c.byIP))
	for addr, n := range c.byIP {
		out = append(out, rankedClient{addr, addr.String(), n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].total != out[j].total {
			return out[i].total > out[j].total
		}
		return out[i].ip < out[j].ip
	})
	return out
}

func (l *logFile) countClient(line []byte, status int, request string) {
	agent := ""
	if ua, ok := userAgent(line); ok {
		agent = cleanUserAgent(ua)
		if l.userAgents == nil {
			l.userAgents = counter{}
		}
		l.userAgents.add(agent)
	}

	if ip, ok := clientIP(line); ok {
		l.clients.add(ip, status, request, agent)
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
	ranked := l.clients.ranked()
	out := make([]Client, 0, maxPatterns)
	for _, r := range ranked[:min(len(ranked), maxPatterns)] {
		out = append(out, Client{
			IP: r.ip, Count: r.total, Status4xx: r.s4xx, Status5xx: r.s5xx,
			Paths:      r.details[detailRequests].requests(maxClientRequests),
			UserAgents: r.details[detailUserAgents].userAgents(maxClientUserAgents),
		})
	}

	return &out
}

func (l *logFile) userAgentsJSON() *[]UserAgent {
	out := l.userAgents.userAgents(maxPatterns)
	return &out
}

func (c counter) userAgents(n int) []UserAgent {
	out := []UserAgent{}
	for _, key := range c.top(n) {
		out = append(out, UserAgent{UserAgent: key, Count: c[key]})
	}
	return out
}

func limitClientDetails(logs []Log, limit int) {
	for rank := range maxPatterns {
		for _, l := range logs {
			if l.TopClients == nil || rank >= len(*l.TopClients) {
				continue
			}
			c := &(*l.TopClients)[rank]
			data, err := json.Marshal(c)
			limit -= len(data)
			if err != nil || limit < 0 {
				c.Paths, c.UserAgents = []Request{}, []UserAgent{}
			}
		}
	}
}
