package cloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const document = `{"accountId":"123456789012","architecture":"x86_64","availabilityZone":"ap-northeast-1a","imageId":"ami-0123456789abcdef0","instanceId":"i-0123456789abcdef0","instanceType":"t3.micro","pendingTime":"2026-12-01T00:00:00Z","privateIp":"10.0.0.10","region":"ap-northeast-1","version":"2017-09-30"}`

// imds は、IMDSv2 の代わりのサーバー。
type imds struct {
	mu        sync.Mutex
	token     string
	doc       string
	tokenCode int
	// gets は、識別の文書の GET の回数（トークンの有無を問わない）。
	gets atomic.Int32
	// bad は、決まった形でないリクエストの理由。
	bad []string
}

func newIMDS(t *testing.T) (*imds, *httptest.Server) {
	m := &imds{token: "AQAEAtoken==", doc: document, tokenCode: http.StatusOK}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.URL.Path {
		case "/latest/api/token":
			if r.Method != http.MethodPut || r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "300" {
				m.bad = append(m.bad, "token: "+r.Method)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(m.tokenCode)
			if m.tokenCode == http.StatusOK {
				w.Write([]byte(m.token))
			}
		case "/latest/dynamic/instance-identity/document":
			m.gets.Add(1)
			if r.Method != http.MethodGet || r.Header.Get("X-aws-ec2-metadata-token") != m.token {
				// IMDSv2 を必須にしたインスタンスと同じく、トークンが無ければ断る
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Write([]byte(m.doc))
		default:
			m.bad = append(m.bad, "path: "+r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return m, server
}

func TestReadEC2(t *testing.T) {
	m, server := newIMDS(t)

	identity, err := ReadEC2(context.Background(), HTTPClient(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{Provider: "aws", InstanceID: "i-0123456789abcdef0", Region: "ap-northeast-1", AccountID: "123456789012"}
	if *identity != want {
		t.Fatalf("unexpected: %+v", identity)
	}
	if len(m.bad) > 0 {
		t.Fatalf("決まった形でないリクエスト: %v", m.bad)
	}
}

func TestReadEC2DoesNotFallBackToIMDSv1(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed} {
		m, server := newIMDS(t)
		m.tokenCode = code

		if identity, err := ReadEC2(context.Background(), HTTPClient(), server.URL); err == nil || identity != nil {
			t.Fatalf("HTTP %d: トークンが無いのに読めた: %+v", code, identity)
		}
		if n := m.gets.Load(); n != 0 {
			t.Fatalf("HTTP %d: トークンなしで識別の文書を読みに行った（%d回）", code, n)
		}
	}

	// 空のトークン
	m, server := newIMDS(t)
	m.token = "  "
	if _, err := ReadEC2(context.Background(), HTTPClient(), server.URL); err == nil {
		t.Fatal("空のトークンで読めた")
	}
	if m.gets.Load() != 0 {
		t.Fatal("空のトークンで識別の文書を読みに行った")
	}
}

func TestReadEC2DropsInvalidValues(t *testing.T) {
	for name, doc := range map[string]string{
		"instance":    `{"instanceId":"i-XYZ","region":"ap-northeast-1","accountId":"123456789012"}`,
		"instance-mi": `{"instanceId":"mi-0123456789abcdef0","region":"ap-northeast-1","accountId":"123456789012"}`,
		"region":      `{"instanceId":"i-0123456789abcdef0","region":"Tokyo","accountId":"123456789012"}`,
		"account":     `{"instanceId":"i-0123456789abcdef0","region":"ap-northeast-1","accountId":"12345"}`,
		"empty":       `{}`,
		"json":        `not json`,
		"inject":      `{"instanceId":"i-0123456789abcdef0\n","region":"ap-northeast-1","accountId":"123456789012"}`,
	} {
		m, server := newIMDS(t)
		m.doc = doc
		if identity, err := ReadEC2(context.Background(), HTTPClient(), server.URL); err == nil {
			t.Fatalf("%s: 決まった形でない値を受け付けた: %+v", name, identity)
		}
	}

	// GovCloud・中国・欧州ソブリンクラウドなどのリージョン、短い（古い）インスタンスID
	for _, doc := range []string{
		`{"instanceId":"i-0123abcd","region":"us-gov-west-1","accountId":"000000000000"}`,
		`{"instanceId":"i-0123456789abcdef0","region":"cn-northwest-1","accountId":"123456789012"}`,
		`{"instanceId":"i-0123456789abcdef0","region":"eusc-de-east-1","accountId":"123456789012"}`,
	} {
		m, server := newIMDS(t)
		m.doc = doc
		if _, err := ReadEC2(context.Background(), HTTPClient(), server.URL); err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
	}
}

func TestReadEC2LimitsAndRedirects(t *testing.T) {
	// 大きすぎる応答は読まない
	m, server := newIMDS(t)
	m.doc = `{"instanceId":"i-0123456789abcdef0","x":"` + strings.Repeat("a", maxBody) + `"}`
	if _, err := ReadEC2(context.Background(), HTTPClient(), server.URL); err == nil || !strings.Contains(err.Error(), "大きすぎます") {
		t.Fatalf("大きすぎる応答を読んだ: %v", err)
	}

	// 転送は辿らない
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { followed.Store(true) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirect.Close()
	if _, err := ReadEC2(context.Background(), HTTPClient(), redirect.URL); err == nil || followed.Load() {
		t.Fatal("転送を辿った")
	}

	// プロキシを使わない
	if HTTPClient().Transport.(*http.Transport).Proxy != nil {
		t.Fatal("プロキシを使う")
	}

	// 待たない
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()
	start := time.Now()
	if _, err := ReadEC2(context.Background(), HTTPClient(), slow.URL); err == nil {
		t.Fatal("応答の無いサーバーで読めた")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("待ちすぎた: %s", elapsed)
	}
}

func TestWatcherKeepsLastGoodAndSchedules(t *testing.T) {
	m, server := newIMDS(t)
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	w := &Watcher{client: HTTPClient(), endpoint: server.URL, now: func() time.Time { return now }}

	if w.Current() != nil {
		t.Fatal("読む前に値がある")
	}

	// 読めたら覚え、6時間後に読み直す
	if err := w.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := w.Current(); got == nil || got.InstanceID != "i-0123456789abcdef0" {
		t.Fatalf("unexpected: %+v", got)
	}
	if !w.Next().Equal(now.Add(RefreshInterval)) {
		t.Fatalf("次に読む時刻: %s", w.Next())
	}

	// 読めなくなっても（一時的な失敗・決まった形でない値）、最後に読めた値を使い続ける
	m.tokenCode = http.StatusInternalServerError
	for i, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		if err := w.Refresh(context.Background()); err == nil {
			t.Fatal("失敗しない")
		}
		if got := w.Current(); got == nil || got.InstanceID != "i-0123456789abcdef0" {
			t.Fatalf("%d回目の失敗で、最後に読めた値を落とした", i+1)
		}
		if !w.Next().Equal(now.Add(want)) {
			t.Fatalf("%d回目の失敗: 次に読むまで %s ではない（%s）", i+1, want, w.Next().Sub(now))
		}
	}
	m.tokenCode = http.StatusOK
	m.doc = `{"instanceId":"bad","region":"ap-northeast-1","accountId":"123456789012"}`
	if err := w.Refresh(context.Background()); err == nil || w.Current() == nil {
		t.Fatal("決まった形でない値で、最後に読めた値を落とした")
	}

	// 失敗が続いても、6時間より間を空けない（EC2 でないサーバーは、6時間ごとに試す）
	m.tokenCode = http.StatusNotFound
	for i := 0; i < 20; i++ {
		w.Refresh(context.Background())
	}
	if !w.Next().Equal(now.Add(RefreshInterval)) {
		t.Fatalf("失敗が続いたときの間隔: %s", w.Next().Sub(now))
	}

	// 別のインスタンスとして読めたら、新しい値にし、間隔を最初からにする
	m.tokenCode = http.StatusOK
	m.doc = `{"instanceId":"i-0fedcba9876543210","region":"us-east-1","accountId":"210987654321"}`
	if err := w.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := w.Current(); got.InstanceID != "i-0fedcba9876543210" || got.Region != "us-east-1" {
		t.Fatalf("unexpected: %+v", got)
	}
	m.tokenCode = http.StatusNotFound
	w.Refresh(context.Background())
	if !w.Next().Equal(now.Add(firstRetry)) {
		t.Fatalf("読めた後の失敗で、間隔を最初からにしない: %s", w.Next().Sub(now))
	}

	// 返した値を書き換えても、覚えた値は変わらない
	w.Current().InstanceID = "x"
	if w.Current().InstanceID != "i-0fedcba9876543210" {
		t.Fatal("覚えた値が書き換わった")
	}
}

func TestWatcherNeverReadNotEC2(t *testing.T) {
	m, server := newIMDS(t)
	m.tokenCode = http.StatusNotFound
	w := &Watcher{client: HTTPClient(), endpoint: server.URL, now: time.Now}
	w.Refresh(context.Background())
	if w.Current() != nil {
		t.Fatal("読めていないのに値がある")
	}
}

func TestWatcherRun(t *testing.T) {
	_, server := newIMDS(t)
	w := &Watcher{client: HTTPClient(), endpoint: server.URL, now: time.Now}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	// 起動の直後に読む
	deadline := time.Now().Add(3 * time.Second)
	for w.Current() == nil {
		if time.Now().After(deadline) {
			t.Fatal("起動の直後に読まない")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("止まらない")
	}
}
