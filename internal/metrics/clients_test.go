package metrics

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCleanUserAgent(t *testing.T) {
	cases := map[string]string{
		"Mozilla/5.0 (X11; Linux x86_64)": "Mozilla/5.0 (X11; Linux x86_64)",
		"-":                               "-",
		"":                                "-",
		"  ":                              "-",
		"curl/8.0\x00\x1b[31m\x7f":        "curl/8.0[31m",
		"bad\xffutf8":                     "badutf8",
		strings.Repeat("あ", 301):          strings.Repeat("あ", 300),
		"a\u0085b":                        "ab",
	}
	for in, want := range cases {
		if got := cleanUserAgent([]byte(in)); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestTopClients(t *testing.T) {
	c, dir, now := setupLogs(t)
	access := filepath.Join(dir, "access.log")
	common := filepath.Join(dir, "common.log")
	appendLog(t, access)
	appendLog(t, common)
	c.SetLogs([]LogSpec{
		{Path: access, Software: "nginx", Kind: "access", Format: "combined"},
		{Path: common, Software: "apache", Kind: "access", Format: "common"},
	})
	c.SetLogExclude([]string{"WebProxied"}, []string{"35.79.105.81"})
	appendLog(t, access,
		accessLine("203.0.113.5", "/.env", 404, "Scanner/1.0"),
		accessLine("203.0.113.5", "/.git/HEAD", 403, "Scanner/1.0"),
		accessLine("203.0.113.5", "/", 502, "Scanner/1.0"),
		accessLine("::ffff:198.51.100.7", "/", 200, "-"),
		accessLine("2001:DB8::1", "/", 200, ""),
		accessLine("35.79.105.81", "/.env", 404, webproxiedUA),
		"0.053 0.051 - 192.0.2.9 - user [15/Dec/2026:06:02:04 +0000] \"GET / HTTP/1.1\" 200 10 \"-\" \"Mozilla/5.0\"\n",
		"garbage\n")
	appendLog(t, common, `192.0.2.1 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10`+"\n")
	*now = now.Add(time.Minute)

	byPath := map[string]Log{}
	for _, l := range c.Collect(t.Context()).Logs {
		byPath[l.Path] = l
	}

	wantClients := []Client{
		{"203.0.113.5", 3, 2, 1},
		{"192.0.2.9", 1, 0, 0},
		{"198.51.100.7", 1, 0, 0},
		{"2001:db8::1", 1, 0, 0},
	}
	if got := *byPath[access].TopClients; !reflect.DeepEqual(got, wantClients) {
		t.Fatalf("top_clients: %+v", got)
	}
	wantAgents := []UserAgent{{"Scanner/1.0", 3}, {"-", 2}, {"Mozilla/5.0", 1}}
	if got := *byPath[access].TopUserAgents; !reflect.DeepEqual(got, wantAgents) {
		t.Fatalf("top_user_agents: %+v", got)
	}

	if got := *byPath[common].TopClients; !reflect.DeepEqual(got, []Client{{"192.0.2.1", 1, 0, 0}}) {
		t.Fatalf("common の top_clients: %+v", got)
	}
	if got := *byPath[common].TopUserAgents; len(got) != 0 {
		t.Fatalf("common の top_user_agents: %+v", got)
	}

	c.Commit()
	*now = now.Add(time.Minute)
	l := c.Collect(t.Context()).Logs[0]
	if len(*l.TopClients) != 0 || len(*l.TopUserAgents) != 0 {
		t.Fatalf("送った後: %+v %+v", *l.TopClients, *l.TopUserAgents)
	}
}

func TestTopClientsLimit(t *testing.T) {
	c, dir, now := setupLogs(t)
	access := filepath.Join(dir, "access.log")
	appendLog(t, access)
	c.SetLogs([]LogSpec{{Path: access, Software: "nginx", Kind: "access", Format: "combined"}})
	var lines []string
	for i := 0; i < 30; i++ {
		ip := "10.0.0." + strconv.Itoa(i)
		for j := 0; j <= i; j++ {
			lines = append(lines, accessLine(ip, "/", 200, "UA-"+strconv.Itoa(i)))
		}
	}
	for i := 0; i < maxPatternKeys+100; i++ {
		lines = append(lines, accessLine("10.1."+strconv.Itoa(i/256)+"."+strconv.Itoa(i%256), "/", 200, "once-"+strconv.Itoa(i)))
	}
	appendLog(t, access, lines...)
	*now = now.Add(time.Minute)

	l := c.Collect(t.Context()).Logs[0]
	clients, agents := *l.TopClients, *l.TopUserAgents
	if len(clients) != maxPatterns || clients[0] != (Client{"10.0.0.29", 30, 0, 0}) || clients[maxPatterns-1].Count != 11 {
		t.Fatalf("top_clients: %+v", clients)
	}
	if len(agents) != maxPatterns || agents[0] != (UserAgent{"UA-29", 30}) {
		t.Fatalf("top_user_agents: %+v", agents)
	}
}
