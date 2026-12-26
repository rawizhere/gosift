package httpclient

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/rawizhere/gosift/internal/config"
)

func newTestClient(t *testing.T, retries int) *Client {
	t.Helper()
	cfg := &config.Config{ParseRetries: retries, ParseRetryBackoff: time.Millisecond, ParseInterval: time.Hour, ParseTimeout: 5 * time.Second, StoreRPS: 1000}
	c, err := New(cfg, slog.Default())
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return c
}

func TestDoRetriesNotFound(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()

	c := newTestClient(t, 3)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := c.Do(context.Background(), req, "komissionki")
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestDoGivesUpNotFound(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := newTestClient(t, 2)
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, err := c.Do(context.Background(), req, "komissionki")
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestGetBytesDoesNotRetryNotFound(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := newTestClient(t, 3)
	_, err := c.GetBytes(context.Background(), srv.URL)
	if err == nil {
		t.Fatal("want error")
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

type countingBody struct {
	io.Reader
	closed int
}

func (b *countingBody) Close() error { b.closed++; return nil }

func TestResponseClose(t *testing.T) {
	body := &countingBody{Reader: strings.NewReader("unread")}
	resp := fromFHTTP(&fhttp.Response{Body: body}, nil)
	if err := resp.Body.Close(); err != nil || body.closed != 1 {
		t.Fatalf("close=%d err=%v", body.closed, err)
	}
	if fromFHTTP(&fhttp.Response{}, nil).Body != http.NoBody {
		t.Fatal("missing empty body")
	}
}

func TestConcurrentFirstDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	c := newTestClient(t, 0)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 12 {
		wg.Go(func() {
			<-start
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			resp, err := c.Do(t.Context(), req, "store")
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
		})
	}
	close(start)
	wg.Wait()
}

func TestRetryAfter(t *testing.T) {
	if retryAfter("999999") != maxRetryAfter || retryAfter("invalid") != 0 {
		t.Fatal("retry delay bounds")
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, 1)
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	start := time.Now()
	resp, err := c.Do(t.Context(), req, "store")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if time.Since(start) < time.Second || resp.StatusCode != 200 {
		t.Fatal("ignored retry delay")
	}
}

func TestCancelBackoff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	c := newTestClient(t, 1)
	c.cfg.ParseRetryBackoff = time.Minute
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	_, err := c.Do(ctx, req, "store")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
}

func TestGetBytesTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(make([]byte, maxImageBytes+1)) }))
	defer srv.Close()
	data, err := newTestClient(t, 0).GetBytes(t.Context(), srv.URL)
	if data != nil || err == nil || !strings.Contains(err.Error(), "payload too large") {
		t.Fatalf("len=%d err=%v", len(data), err)
	}
}
