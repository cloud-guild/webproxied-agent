// Package client は、アプリ（WebProxied）へ、集めたデータをHTTPSで送る。サーバー側で受信用のポートを開ける必要はない。
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client は、アプリのAPIの呼び出し。
type Client struct {
	APIURL    string
	Token     string
	UserAgent string
	HTTP      *http.Client
}

// Response は、アプリからの応答（次の送信の間隔や、自動更新の設定、集める情報の指定）。
type Response struct {
	ServerID        int64 `json:"server_id"`
	IntervalSeconds int   `json:"interval_seconds"`
	AutoUpdate      *bool `json:"auto_update"`
	// InventoryDue は、次の送信で、分析のためのサーバーの情報（inventory）を送るか。
	InventoryDue bool `json:"inventory_due"`
	// WatchServices は、監視するサービスの名前。応答に無ければ（null）今の指定のまま、空の配列なら監視をやめる。
	WatchServices []string `json:"watch_services"`
	// AccessLogs は、5xxの割合を数えるアクセスログ（古い形。Logs があれば使わない）。応答に無ければ今の指定のまま、空の配列なら数えるのをやめる。
	AccessLogs []AccessLog `json:"access_logs"`
	// Logs は、件数を数えるログ（アクセスログ・エラーログ）。応答に無ければ AccessLogs を使い、空の配列なら数えるのをやめる。
	Logs []Log `json:"logs"`
	// AppDirectories は、ライブラリの版を読むアプリケーションのディレクトリ。応答に無ければ今の指定のまま、空の配列なら読むのをやめる。
	AppDirectories []string `json:"app_directories"`
	// UpdateRequest は、WebProxiedの画面で「今すぐ更新する」と依頼されたときの、依頼ごとの値（済むまで、毎回同じ値）。依頼が無ければ空。
	UpdateRequest string `json:"update_request"`
	// LogExclude は、アクセスログの集計から除く行の条件（{"user_agents": [...], "ips": [...]}）。
	// 形の違う値で応答のすべてを読めなくならないよう、ExcludeRules で、値ごとに読む。応答に無ければ（null も）今の条件のまま。
	LogExclude  json.RawMessage `json:"log_exclude"`
	OSUpdate    json.RawMessage `json:"os_update"`
	OSUpdateAck string          `json:"os_update_ack"`
}

// ExcludeRules は、log_exclude を読む。応答に無ければ ok は偽。形の違う値（オブジェクト・配列・文字列でない）は捨てる。
func (r *Response) ExcludeRules() (userAgents, ips []string, ok bool) {
	if len(r.LogExclude) == 0 || string(r.LogExclude) == "null" {
		return nil, nil, false
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(r.LogExclude, &fields) != nil {
		// オブジェクトでなければ、何も除かない
		return []string{}, []string{}, true
	}

	return stringsOf(fields["user_agents"]), stringsOf(fields["ips"]), true
}

// stringsOf は、配列の中の文字列だけを返す（配列でなければ空）。
func stringsOf(raw json.RawMessage) []string {
	var items []json.RawMessage
	out := []string{}
	if json.Unmarshal(raw, &items) != nil {
		return out
	}
	for _, item := range items {
		// null も string に読めてしまうため、文字列の要素だけを読む
		var s string
		if len(item) > 0 && item[0] == '"' && json.Unmarshal(item, &s) == nil {
			out = append(out, s)
		}
	}

	return out
}

// AccessLog は、数えるアクセスログ（場所と形式）。
type AccessLog struct {
	Path   string `json:"path"`
	Format string `json:"format"`
}

// Log は、数えるログ（場所・ソフトウェア・種類・形式）。
type Log struct {
	Path     string `json:"path"`
	Software string `json:"software"`
	Kind     string `json:"kind"`
	Format   string `json:"format"`
}

// ErrUnauthorized は、トークンが無効なとき（サーバーの登録が削除された・トークンを作り直した）。
type ErrUnauthorized struct{}

func (ErrUnauthorized) Error() string {
	return "トークンが無効です（サーバーの登録を確認し、新しいトークンで設定し直してください）"
}

// New は、クライアントを作る。
func New(apiURL, token, userAgent string) *Client {
	// 転送は辿らない（トークンを別の宛先へ送らない）
	return &Client{APIURL: apiURL, Token: token, UserAgent: userAgent, HTTP: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Report は、データを送る。
func (c *Client) Report(ctx context.Context, payload any) (*Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL+"/api/agent/v1/report", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)

	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return nil, ErrUnauthorized{}
	case res.StatusCode < 200 || res.StatusCode >= 300:
		return nil, fmt.Errorf("アプリが %d を返しました", res.StatusCode)
	}

	var out Response
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("応答を読めませんでした: %w", err)
	}

	return &out, nil
}
