package metrics

import (
	"fmt"
	"net/netip"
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
	c.SetLogExclude([]string{"WebProxied"}, []string{"203.0.113.77"})
	appendLog(t, access,
		accessLine("203.0.113.5", "/.env", 404, "Scanner/1.0"),
		accessLine("203.0.113.5", "/.git/HEAD", 403, "Scanner/1.0"),
		accessLine("203.0.113.5", "/", 502, "Scanner/1.0"),
		accessLine("::ffff:198.51.100.7", "/", 200, "-"),
		accessLine("2001:DB8::1", "/", 200, ""),
		accessLine("203.0.113.77", "/.env", 404, webproxiedUA),
		"0.053 0.051 - 192.0.2.9 - user [15/Dec/2026:06:02:04 +0000] \"GET / HTTP/1.1\" 200 10 \"-\" \"Mozilla/5.0\"\n",
		"garbage\n")
	appendLog(t, common, `192.0.2.1 - - [15/Dec/2026:10:00:00 +0900] "GET / HTTP/1.1" 200 10`+"\n")
	*now = now.Add(time.Minute)

	byPath := map[string]Log{}
	for _, l := range c.Collect(t.Context()).Logs {
		byPath[l.Path] = l
	}

	wantClients := []Client{
		{"203.0.113.5", 3, 2, 1, []Request{{"GET", "/", "5xx", 1}, {"GET", "/.env", "4xx", 1}, {"GET", "/.git/HEAD", "4xx", 1}}, []UserAgent{{"Scanner/1.0", 3}}},
		{"192.0.2.9", 1, 0, 0, []Request{{"GET", "/", "2xx", 1}}, []UserAgent{{"Mozilla/5.0", 1}}},
		{"198.51.100.7", 1, 0, 0, []Request{{"GET", "/", "2xx", 1}}, []UserAgent{{"-", 1}}},
		{"2001:db8::1", 1, 0, 0, []Request{{"GET", "/", "2xx", 1}}, []UserAgent{{"-", 1}}},
	}
	if got := *byPath[access].TopClients; !reflect.DeepEqual(got, wantClients) {
		t.Fatalf("top_clients: %+v", got)
	}
	wantAgents := []UserAgent{{"Scanner/1.0", 3}, {"-", 2}, {"Mozilla/5.0", 1}}
	if got := *byPath[access].TopUserAgents; !reflect.DeepEqual(got, wantAgents) {
		t.Fatalf("top_user_agents: %+v", got)
	}

	if got := *byPath[common].TopClients; !reflect.DeepEqual(got, []Client{{"192.0.2.1", 1, 0, 0, []Request{{"GET", "/", "2xx", 1}}, []UserAgent{}}}) {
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
	if len(clients) != maxPatterns || clients[0].IP != "10.0.0.29" || clients[0].Count != 30 || clients[maxPatterns-1].Count != 11 {
		t.Fatalf("top_clients: %+v", clients)
	}
	if len(agents) != maxPatterns || agents[0] != (UserAgent{"UA-29", 30}) {
		t.Fatalf("top_user_agents: %+v", agents)
	}
}

func TestClientDetails(t *testing.T) {
	l := &logFile{kind: LogKindAccess, budget: time.Hour}
	for i := range 8 {
		for range i + 1 {
			l.countLine([]byte(accessLine("203.0.113.5", "/p"+string(rune('a'+i))+"?token=x", 404, "UA-"+strconv.Itoa(i))))
		}
	}
	l.countLine([]byte(accessLine("203.0.113.5", "/ws", 101, "UA-7")))
	l.countLine([]byte(accessLine("198.51.100.7", "http://example.com/x", 200, strings.Repeat("a", 400))))
	l.countLine([]byte(`198.51.100.7 - - [15/Dec/2026:10:00:00 +0900] "\x16\x03" 400 0 "-" "-"`))

	want := []Client{
		{"203.0.113.5", 37, 36, 0,
			[]Request{{"GET", "/ph", "4xx", 8}, {"GET", "/pg", "4xx", 7}, {"GET", "/pf", "4xx", 6}, {"GET", "/pe", "4xx", 5}, {"GET", "/pd", "4xx", 4}},
			[]UserAgent{{"UA-7", 9}, {"UA-6", 7}, {"UA-5", 6}}},
		{"198.51.100.7", 2, 1, 0,
			[]Request{{"-", "-", "4xx", 1}, {"GET", "<url>", "2xx", 1}},
			[]UserAgent{{"-", 1}, {strings.Repeat("a", 300), 1}}},
	}
	if got := *l.clientsJSON(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func checkClientKeys(t *testing.T, c *clientCounter) {
	t.Helper()
	for kind, limit := range maxDetailKeys {
		sum := 0
		for _, n := range c.byIP {
			sum += len(n.details[kind])
			if len(n.details[kind]) > maxDetailKeysPerIP[kind] {
				t.Fatalf("kind %d: 1つのIPに %d keys", kind, len(n.details[kind]))
			}
		}
		if sum != c.keys[kind] || sum > limit {
			t.Fatalf("kind %d: %d keys, counted %d, limit %d", kind, sum, c.keys[kind], limit)
		}
	}
	if len(c.byIP) > maxClients {
		t.Fatalf("%d clients", len(c.byIP))
	}
}

func TestClientDetailLimits(t *testing.T) {
	var c clientCounter
	for i := range 2000 {
		for j := range 100 {
			if j >= maxPatterns && i%2 == 0 {
				continue
			}
			key := fmt.Sprintf("%d-%d", j, i)
			if i%10 < 2 {
				key = "frequent"
			}
			c.add(netip.AddrFrom4([4]byte{10, 0, 0, byte(j)}), 404, "GET\x00/"+key+"\x004xx", key)
		}
		if i%200 == 0 {
			checkClientKeys(t, &c)
		}
	}
	checkClientKeys(t, &c)

	clients := *(&logFile{clients: c}).clientsJSON()
	if len(clients) != maxPatterns {
		t.Fatalf("%d clients", len(clients))
	}
	for _, client := range clients {
		if client.Count != 2000 || client.Status4xx != 2000 || client.Paths[0] != (Request{"GET", "/frequent", "4xx", 400}) || client.UserAgents[0] != (UserAgent{"frequent", 400}) {
			t.Fatalf("%+v", client)
		}
	}
}

func TestManyClients(t *testing.T) {
	var c clientCounter
	add := func(i int) {
		ip := netip.AddrFrom4([4]byte{10, 1, byte(i / 256), byte(i)})
		c.add(ip, 200, fmt.Sprintf("GET\x00/%d\x002xx", i), fmt.Sprintf("UA-%d", i))
	}
	for range 10 {
		for i := range 3000 {
			add(i)
		}
	}
	late := netip.MustParseAddr("203.0.113.5")
	for range 11 {
		c.add(late, 404, "GET\x00/.env\x004xx", "Scanner")
	}
	checkClientKeys(t, &c)
	want := Client{"203.0.113.5", 11, 11, 0, []Request{{"GET", "/.env", "4xx", 11}}, []UserAgent{{"Scanner", 11}}}
	got := *(&logFile{clients: c}).clientsJSON()
	if !reflect.DeepEqual(got[0], want) || got[1].Count != 10 {
		t.Fatalf("%+v", got[:2])
	}

	for i := range 3 * maxClients {
		add(3000 + i)
	}
	checkClientKeys(t, &c)
	if got := *(&logFile{clients: c}).clientsJSON(); got[0].Count != 11 || got[1].Count != 10 {
		t.Fatalf("%+v", got[:2])
	}
}

func TestLimitClientDetails(t *testing.T) {
	client := func(ip string) Client {
		return Client{ip, 1, 0, 0, []Request{{"GET", "/", "2xx", 1}}, []UserAgent{{"a", 1}}}
	}
	first, second := []Client{client("192.0.2.1"), client("192.0.2.2")}, []Client{client("192.0.2.3")}
	size := len(mustJSON(t, first[0]))
	limitClientDetails([]Log{{TopClients: &first}, {}, {TopClients: &second}}, 2*size)
	if len(first[0].Paths) != 1 || len(second[0].UserAgents) != 1 {
		t.Fatalf("上位の内訳が無い: %+v %+v", first, second)
	}
	if got := mustJSON(t, first[1]); got != `{"ip":"192.0.2.2","count":1,"status_4xx":0,"status_5xx":0,"paths":[],"user_agents":[]}` {
		t.Fatal(got)
	}
}

func BenchmarkCountAccessLine(b *testing.B) {
	lines := make([][]byte, 200000)
	for i := range lines {
		lines[i] = []byte(accessLine(fmt.Sprintf("10.%d.%d.%d", i%7, i%11, i%200), fmt.Sprintf("/%c%c%c/x", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26), 404, fmt.Sprintf("UA-%d", i%5000)))
	}
	l := &logFile{kind: LogKindAccess, budget: time.Hour}
	i := 0
	b.ReportAllocs()
	for b.Loop() {
		l.countLine(lines[i%len(lines)])
		i++
	}
}
