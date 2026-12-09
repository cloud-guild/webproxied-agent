// Package cloud は、クラウドのインスタンスの識別の情報（EC2 のインスタンスID・リージョン・アカウントID）を読む。
// WebProxied が、サーバーをクラウドのインスタンスに自動で紐づけるために使う。読み取りだけを行う。
//
// 読むのは、EC2 のインスタンスメタデータサービス（IMDSv2）の、インスタンスの識別の文書（instance-identity/document）だけで、
// ユーザーデータ・IAM の認証情報・タグなどは読まない。IMDSv1（トークンなしの GET）へは切り替えない。
package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// IMDSEndpoint は、EC2 のインスタンスメタデータサービスの場所。
const IMDSEndpoint = "http://169.254.169.254"

// tokenTTL は、IMDSv2 のトークンの有効期間（秒）。読むたびに取り直す。
const tokenTTL = "300"

// maxBody は、IMDS の応答の大きさの上限。
const maxBody = 64 << 10

// RefreshInterval は、読めた後に読み直す間隔。
const RefreshInterval = 6 * time.Hour

// firstRetry は、読めなかったときに、次に試すまでの最初の間隔（失敗するたびに倍にし、RefreshInterval まで延ばす）。
// 起動の直後にネットワークが整っていない場合に、少し後で読み直すため。EC2 でないサーバーでも、数回の後は6時間ごとになる。
const firstRetry = 5 * time.Minute

var (
	instanceIDPattern = regexp.MustCompile(`^i-[0-9a-f]{8,17}$`)
	// regionPattern は、リージョンの形（ap-northeast-1・us-gov-west-1・cn-north-1・欧州ソブリンクラウドの eusc-de-east-1 など）。
	regionPattern    = regexp.MustCompile(`^[a-z]{2,4}(-[a-z]+)+-\d+$`)
	accountIDPattern = regexp.MustCompile(`^\d{12}$`)
)

// Identity は、クラウドのインスタンスの識別の情報。送る host.cloud の形。
type Identity struct {
	Provider   string `json:"provider"`
	InstanceID string `json:"instance_id"`
	Region     string `json:"region"`
	AccountID  string `json:"account_id"`
}

// Valid は、決まった形か（違えば送らない）。
func (i Identity) Valid() bool {
	return i.Provider == "aws" &&
		instanceIDPattern.MatchString(i.InstanceID) &&
		regionPattern.MatchString(i.Region) &&
		accountIDPattern.MatchString(i.AccountID)
}

// HTTPClient は、IMDS を読むための専用のクライアント。プロキシを使わず（HTTP(S)_PROXY を見ない）、
// 待つ時間を短くし（接続1秒・全体2秒）、転送は辿らない。
func HTTPClient() *http.Client {
	return &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            (&net.Dialer{Timeout: time.Second}).DialContext,
			ResponseHeaderTimeout:  2 * time.Second,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxBody,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ReadEC2 は、IMDSv2 で、EC2 のインスタンスの識別の情報を読む。読めない・決まった形でなければ、エラーを返す。
func ReadEC2(ctx context.Context, client *http.Client, endpoint string) (*Identity, error) {
	token, err := request(ctx, client, http.MethodPut, endpoint+"/latest/api/token", map[string]string{
		"X-aws-ec2-metadata-token-ttl-seconds": tokenTTL,
	})
	if err != nil {
		return nil, fmt.Errorf("トークンを取れませんでした: %w", err)
	}

	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("トークンを取れませんでした: 空・不正な値です")
	}

	body, err := request(ctx, client, http.MethodGet, endpoint+"/latest/dynamic/instance-identity/document", map[string]string{
		"X-aws-ec2-metadata-token": token,
	})
	if err != nil {
		return nil, fmt.Errorf("インスタンスの識別の文書を読めませんでした: %w", err)
	}

	var doc struct {
		InstanceID string `json:"instanceId"`
		Region     string `json:"region"`
		AccountID  string `json:"accountId"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return nil, fmt.Errorf("インスタンスの識別の文書を読めませんでした: %w", err)
	}

	identity := &Identity{Provider: "aws", InstanceID: doc.InstanceID, Region: doc.Region, AccountID: doc.AccountID}
	if !identity.Valid() {
		return nil, errors.New("インスタンスの識別の文書が、決まった形ではありません")
	}

	return identity, nil
}

func request(ctx context.Context, client *http.Client, method, url string, headers map[string]string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return "", err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", res.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxBody {
		return "", errors.New("応答が大きすぎます")
	}

	return string(body), nil
}

// Watcher は、インスタンスの識別の情報を、起動の後と、決まった間隔で読み直して覚える。
// 毎回の送信では読まず、覚えた値を使う。一度読めたら、後で読めなくなっても、最後に読めた値を使い続ける。
type Watcher struct {
	client   *http.Client
	endpoint string
	// now は、今の時刻（テストで差し替える）。
	now func() time.Time

	mu       sync.Mutex
	last     *Identity
	next     time.Time
	backoff  time.Duration
	attempts int
}

// NewWatcher は、IMDS を読む Watcher を作る。
func NewWatcher() *Watcher {
	return &Watcher{client: HTTPClient(), endpoint: IMDSEndpoint, now: time.Now}
}

// Current は、最後に読めた値（読めていなければ nil）。
func (w *Watcher) Current() *Identity {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == nil {
		return nil
	}
	identity := *w.last
	return &identity
}

// Refresh は、今読み直す。読めれば覚え、読めなければ、最後に読めた値を残して、次に試すまでの間隔を延ばす。
func (w *Watcher) Refresh(ctx context.Context) error {
	identity, err := ReadEC2(ctx, w.client, w.endpoint)

	w.mu.Lock()
	defer w.mu.Unlock()
	w.attempts++
	now := w.now()
	if err != nil {
		w.backoff = min(max(w.backoff*2, firstRetry), RefreshInterval)
		w.next = now.Add(w.backoff)
		return err
	}

	w.last, w.backoff, w.next = identity, 0, now.Add(RefreshInterval)
	return nil
}

// Next は、次に読み直す時刻。
func (w *Watcher) Next() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.next
}

// Run は、ctx が終わるまで、起動の直後と、決まった間隔で読み直す（送信を待たせないよう、別の goroutine で動かす）。
func (w *Watcher) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		// EC2 でないサーバーでは、毎回の失敗をログに残さない（最初の1回だけ）
		if err := w.Refresh(ctx); err != nil && w.attemptsSoFar() == 1 && ctx.Err() == nil {
			log.Printf("EC2 のインスタンスの情報を読めませんでした（EC2 でなければ問題ありません）: %v", err)
		}

		timer.Reset(max(w.Next().Sub(w.now()), time.Second))
	}
}

func (w *Watcher) attemptsSoFar() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempts
}
