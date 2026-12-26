package emby

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattoddie/emby-mcp/internal/config"
)

// A change that got no clear answer may have been made, so the error says so. Reads and
// requests that never left don't.
func TestUnsureChangesSaySo(t *testing.T) {
	const warning = "may have been made"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/emby") {
		case "/slow":
			time.Sleep(300 * time.Millisecond)
		case "/drop":
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		case "/cut":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		case "/odd":
			_, _ = w.Write([]byte("<html>"))
		case "/502":
			w.WriteHeader(502)
		case "/504":
			w.WriteHeader(504)
		case "/400":
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	c, err := New(config.Emby{URL: srv.URL, APIKey: "k", Timeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, p := range []string{"/slow", "/drop", "/cut", "/odd", "/502", "/504"} {
		var out Obj
		if err := c.Post(ctx, p, nil, nil, &out); err == nil || !strings.Contains(err.Error(), warning) || strings.Contains(err.Error(), "try again shortly") {
			t.Errorf("POST %s: %v", p, err)
		}
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := c.Post(short, "/slow", nil, nil, nil); err == nil || !strings.Contains(err.Error(), warning) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled POST: %v", err)
	}
	if err := c.Post(ctx, "/400", nil, nil, nil); err == nil || strings.Contains(err.Error(), warning) {
		t.Errorf("refused POST: %v", err)
	}
	for _, p := range []string{"/slow", "/drop", "/cut", "/odd"} {
		var out Obj
		if err := c.Get(ctx, p, nil, &out); err == nil || strings.Contains(err.Error(), warning) {
			t.Errorf("GET %s: %v", p, err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	closed, _ := New(config.Emby{URL: "http://" + addr, APIKey: "k", Timeout: time.Second})
	if err := closed.Post(ctx, "/x", nil, nil, nil); err == nil || strings.Contains(err.Error(), warning) {
		t.Errorf("never sent: %v", err)
	}
}
