package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/client"
)

func TestSender(t *testing.T) {
	status := http.StatusOK
	rejectInventory := false
	var got []bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &body)
		_, inventory := body["inventory"]
		got = append(got, inventory)
		if inventory && rejectInventory {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, `{"server_id":1,"interval_seconds":120,"update_request":"r1"}`)
	}))
	defer srv.Close()

	send := func(s *sender, wantErr bool, want ...bool) {
		t.Helper()
		got = nil
		res, err := s.send(t.Context())
		if (err != nil) != wantErr || (err == nil && res.UpdateRequest != "r1") {
			t.Fatalf("res=%+v err=%v", res, err)
		}
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}

	s := newSender(client.New(srv.URL, "t", "test"), time.Minute)
	status = http.StatusInternalServerError
	send(s, true, false)
	send(s, true, false)
	if s.responded || s.wait() != 4*time.Minute {
		t.Fatalf("responded=%v wait=%s", s.responded, s.wait())
	}
	for range 5 {
		send(s, true, false)
	}
	if s.wait() != 10*time.Minute {
		t.Fatalf("wait=%s", s.wait())
	}

	status = http.StatusOK
	send(s, false, false)
	if !s.responded || s.wait() != 2*time.Minute {
		t.Fatalf("responded=%v wait=%s", s.responded, s.wait())
	}

	rejectInventory = true
	send(s, false, true, false)
	if !s.schedule.due || s.schedule.backoff != minInventoryInterval || s.failures != 0 {
		t.Fatalf("schedule=%+v failures=%d", s.schedule, s.failures)
	}
	send(s, false, false)

	rejectInventory = false
	s.schedule.next = time.Time{}
	send(s, false, true)
	if s.schedule.due {
		t.Fatal("送れた後も、送り直そうとしている")
	}
}
