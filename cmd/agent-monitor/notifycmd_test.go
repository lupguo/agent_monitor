package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeNotifyCfg(t *testing.T, url, token string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	y := fmt.Sprintf("sapaude-msgs:\n  enabled: true\n  url: %q\n  token: %q\n  channel_id: tg_x\n  muid: 12345\n", url, token)
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNotifyTestSends(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	p := writeNotifyCfg(t, srv.URL, "tok")
	var out, errb bytes.Buffer
	if code := notifyMain([]string{"test", "--config", p}, &out, &errb); code != 0 {
		t.Fatalf("code=%d err=%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "status: 200") {
		t.Errorf("out=%q", out.String())
	}
	if !strings.Contains(got, "🧪 测试通知 | ") {
		t.Errorf("body=%s", got)
	}
}

func TestNotifyTestNotReady(t *testing.T) {
	p := writeNotifyCfg(t, "http://127.0.0.1:1", "")
	var out, errb bytes.Buffer
	if code := notifyMain([]string{"test", "--config", p}, &out, &errb); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(errb.String(), "missing=[token]") {
		t.Errorf("err=%q", errb.String())
	}
}

func TestNotifyBadSubcommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := notifyMain([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("code=%d", code)
	}
}
