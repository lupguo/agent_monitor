package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lupguo/agent_monitor/internal/config"
)

func TestClientSend(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request: %s %v", r.Method, r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := NewClient(config.SapaudeMsgs{URL: srv.URL, Token: "tok", ChannelID: "tg_x", MUID: 12345, Timeout: time.Second})
	st, body, err := c.Send(context.Background(), "hi")
	if err != nil || st != 200 || string(body) != `{"ok":true}` {
		t.Fatalf("%d %q %v", st, body, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(gotBody), &m); err != nil {
		t.Fatal(err)
	}
	want := `{"channel_id":"tg_x","content":"hi","recipients":[{"muid":12345}]}`
	b, _ := json.Marshal(m)
	if string(b) != want {
		t.Fatalf("got %s", b)
	}
}

func TestClientNon2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte("bad token"))
	}))
	defer srv.Close()
	c := NewClient(config.SapaudeMsgs{URL: srv.URL, Timeout: time.Second})
	_, _, err := c.Send(context.Background(), "hi")
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad token") {
		t.Fatalf("err = %v", err)
	}
}

func TestClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	c := NewClient(config.SapaudeMsgs{URL: srv.URL, Timeout: 100 * time.Millisecond})
	start := time.Now()
	_, _, err := c.Send(context.Background(), "hi")
	if err == nil || time.Since(start) > time.Second {
		t.Fatalf("err=%v elapsed=%v", err, time.Since(start))
	}
}
