package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestReport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/v1/report" || r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["agent_version"] != "v1.0.0" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		w.Write([]byte(`{"server_id":7,"interval_seconds":60,"auto_update":false}`))
	}))
	defer server.Close()

	res, err := New(server.URL, "secret", "test").Report(context.Background(), map[string]string{"agent_version": "v1.0.0"})
	if err != nil || res.ServerID != 7 || res.AutoUpdate == nil || *res.AutoUpdate {
		t.Fatalf("unexpected: %+v %v", res, err)
	}

	_, err = New(server.URL, "wrong", "test").Report(context.Background(), map[string]string{})
	if !errors.As(err, &ErrUnauthorized{}) {
		t.Fatalf("expected unauthorized, got %v", err)
	}
}

func TestResponseWatchFields(t *testing.T) {
	var absent, cleared, set Response
	json.Unmarshal([]byte(`{"server_id":1}`), &absent)
	json.Unmarshal([]byte(`{"watch_services":[],"access_logs":[],"app_directories":[]}`), &cleared)
	json.Unmarshal([]byte(`{"inventory_due":true,"watch_services":["nginx"],"access_logs":[{"path":"/var/log/nginx/access.log","format":"combined"}],"app_directories":["/var/www/example/current"]}`), &set)

	// 応答に無ければ今の指定のまま（nil）、空の配列なら監視をやめる
	if absent.WatchServices != nil || absent.AccessLogs != nil || absent.AppDirectories != nil || absent.InventoryDue {
		t.Errorf("absent: %+v", absent)
	}
	if cleared.WatchServices == nil || len(cleared.WatchServices) != 0 || cleared.AccessLogs == nil || cleared.AppDirectories == nil {
		t.Errorf("cleared: %+v", cleared)
	}
	if !set.InventoryDue || set.WatchServices[0] != "nginx" || set.AccessLogs[0].Format != "combined" || set.AppDirectories[0] != "/var/www/example/current" {
		t.Errorf("set: %+v", set)
	}
}

func TestUpdateRequest(t *testing.T) {
	body := `{"server_id":7,"interval_seconds":60,"auto_update":false,"update_request":"20261130T090512-3f9a"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body))
	}))
	defer server.Close()
	c := New(server.URL, "secret", "test")

	res, err := c.Report(context.Background(), map[string]string{})
	if err != nil || res.UpdateRequest != "20261130T090512-3f9a" || *res.AutoUpdate {
		t.Fatalf("依頼を読めない: %+v %v", res, err)
	}

	// 古いアプリ（キーが無い）
	body = `{"server_id":7,"interval_seconds":60}`
	res, err = c.Report(context.Background(), map[string]string{})
	if err != nil || res.UpdateRequest != "" {
		t.Fatalf("キーが無いのに依頼がある: %+v %v", res, err)
	}
}

// logs: 応答に無ければ nil（access_logs を使う）、空の配列なら数えるのをやめる
func TestResponseLogs(t *testing.T) {
	var absent, cleared, set Response
	json.Unmarshal([]byte(`{"access_logs":[]}`), &absent)
	json.Unmarshal([]byte(`{"logs":[]}`), &cleared)
	json.Unmarshal([]byte(`{"logs":[{"path":"/var/log/nginx/error.log","software":"nginx","kind":"error"},{"path":"/var/log/nginx/access.log","software":"nginx","kind":"access","format":"combined"}]}`), &set)

	if absent.Logs != nil || cleared.Logs == nil || len(cleared.Logs) != 0 {
		t.Errorf("absent: %+v cleared: %+v", absent, cleared)
	}
	want := []Log{{Path: "/var/log/nginx/error.log", Software: "nginx", Kind: "error"}, {Path: "/var/log/nginx/access.log", Software: "nginx", Kind: "access", Format: "combined"}}
	if len(set.Logs) != 2 || set.Logs[0] != want[0] || set.Logs[1] != want[1] {
		t.Errorf("set: %+v", set.Logs)
	}
}

// log_exclude は、値ごとに読む（形の違う値で、応答のすべてを読めなくならない）
func TestExcludeRules(t *testing.T) {
	cases := []struct {
		body     string
		uas, ips []string
		ok       bool
	}{
		{`{}`, nil, nil, false},
		{`{"log_exclude": null}`, nil, nil, false},
		{`{"log_exclude": {"user_agents": ["WebProxied"], "ips": ["203.0.113.3", "2001:db8::/32"]}}`, []string{"WebProxied"}, []string{"203.0.113.3", "2001:db8::/32"}, true},
		{`{"log_exclude": {"user_agents": [], "ips": []}}`, []string{}, []string{}, true},
		// 文字列でない要素は捨てる。配列でなければ空
		{`{"log_exclude": {"user_agents": ["a", 1, null, {"x": 1}], "ips": "203.0.113.3"}}`, []string{"a"}, []string{}, true},
		{`{"log_exclude": {"user_agents": ["a"]}}`, []string{"a"}, []string{}, true},
		{`{"log_exclude": "x"}`, []string{}, []string{}, true},
	}
	for _, c := range cases {
		var res Response
		if err := json.Unmarshal([]byte(c.body), &res); err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		uas, ips, ok := res.ExcludeRules()
		if ok != c.ok || !reflect.DeepEqual(uas, c.uas) || !reflect.DeepEqual(ips, c.ips) {
			t.Errorf("%s: got %q %q %v", c.body, uas, ips, ok)
		}
	}
}
