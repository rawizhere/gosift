package telegram

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego/telegoapi"

	"github.com/rawizhere/gosift/internal/config"
	"github.com/rawizhere/gosift/internal/httpclient"
	"github.com/rawizhere/gosift/internal/models"
)

func TestFormatCardFitsCaption(t *testing.T) {
	o := models.Offer{Store: "komissionki", Title: strings.Repeat("я", 5000), URL: "https://x.ru"}
	if n := utf16Len(formatCard(o)); n > 1024 {
		t.Errorf("card too long for a caption: %d utf16 units", n)
	}
}

func TestFormatCardURLSchemeGuard(t *testing.T) {
	cases := []struct {
		url      string
		wantLink bool
	}{
		{"https://komissionki.ru/item/1", true},
		{"http://komissionki.ru/item/1", true},
		{"javascript:alert(1)", false},
		{"ftp://example.com/file", false},
		{"/relative/path", false},
		{"", false},
	}
	for _, tc := range cases {
		got := formatCard(models.Offer{Store: "komissionki", Title: "Item", URL: tc.url})
		hasLink := strings.Contains(got, "<a href=")
		if hasLink != tc.wantLink {
			t.Errorf("url %q: hasLink=%v, want %v (card=%q)", tc.url, hasLink, tc.wantLink, got)
		}
	}
}

func TestMakeTextCardsBatching(t *testing.T) {
	cards := []string{
		"<b>Магазин:</b> komissionki\n<b>Товар:</b> A\n",
		"<b>Магазин:</b> komissionki\n<b>Товар:</b> B\n",
	}
	got := makeTextCards(cards)
	if len(got) != 1 {
		t.Fatalf("chunks = %d, want 1", len(got))
	}
	if !strings.Contains(got[0], "A") || !strings.Contains(got[0], "B") {
		t.Errorf("cards not joined: %q", got[0])
	}
}

func TestMakeTextCardsOverflow(t *testing.T) {
	cards := []string{
		"<b>Товар:</b> " + strings.Repeat("а", 2000) + " <a href=\"https://x.ru/1\">1</a>\n\n",
		"<b>Товар:</b> " + strings.Repeat("б", 2000) + " <a href=\"https://x.ru/2\">2</a>\n\n",
		"<b>Товар:</b> " + strings.Repeat("в", 2000) + " <a href=\"https://x.ru/3\">3</a>\n\n",
	}
	chunks := makeTextCards(cards)
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2", len(chunks))
	}
	for i, ch := range chunks {
		if n := utf16Len(ch); n > maxMessageLen {
			t.Errorf("chunk[%d] utf16Len = %d, exceeds %d", i, n, maxMessageLen)
		}
		if strings.Count(ch, "<a ") != strings.Count(ch, "</a>") {
			t.Errorf("chunk[%d] sliced inside HTML tag: %q", i, ch)
		}
	}
	joined := strings.Join(chunks, "")
	for _, card := range cards {
		if !strings.Contains(joined, card) {
			t.Errorf("card missing from chunks")
		}
	}
}

func TestUTF16Len(t *testing.T) {
	cases := []struct {
		s    string
		want int
	}{
		{"abc", 3},
		{"привет", 6},
		{"🔥", 2},
		{"a🔥я", 4},
	}
	for _, tc := range cases {
		if got := utf16Len(tc.s); got != tc.want {
			t.Errorf("utf16Len(%q) = %d, want %d", tc.s, got, tc.want)
		}
	}
}

func TestCategoryRefRoundTrip(t *testing.T) {
	cases := []struct {
		ref       models.CategoryRef
		wantEnc   string
		wantTitle string
	}{
		{models.CategoryRef{}, "", ""},
		{models.CategoryRef{ID: 45}, "child:45", "категория 45"},
		{models.CategoryRef{ID: 45, Title: "Ноутбуки"}, "child:45:Ноутбуки", "Ноутбуки"},
		{models.CategoryRef{ID: 37, Title: "Компьютерная техника", IsParent: true}, "parent:37:Компьютерная техника", "Компьютерная техника"},
	}
	for _, tc := range cases {
		enc := tc.ref.Encode()
		if enc != tc.wantEnc {
			t.Fatalf("Encode(%+v) = %q, want %q", tc.ref, enc, tc.wantEnc)
		}
		if enc == "" {
			continue
		}
		parsed, ok := models.ParseCategoryRef(enc)
		if !ok {
			t.Fatalf("ParseCategoryRef(%q) failed", enc)
		}
		if parsed.DisplayTitle() != tc.wantTitle {
			t.Errorf("DisplayTitle(%q) = %q, want %q", enc, parsed.DisplayTitle(), tc.wantTitle)
		}
	}
}

func TestFetchOfferJPEGsPreservesOrderAndScopesCDNRewrite(t *testing.T) {
	// Distinct synthetic JPEG payloads with marker byte at the end.
	jpegFor := func(tag byte) []byte {
		return []byte{0xFF, 0xD8, 0xFF, 0xE0, tag}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/0.jpg":
			time.Sleep(40 * time.Millisecond)
			_, _ = w.Write(jpegFor('0'))
		case "/1.jpg":
			w.WriteHeader(http.StatusNotFound)
		case "/2.jpg":
			time.Sleep(20 * time.Millisecond)
			_, _ = w.Write(jpegFor('2'))
		case "/3.jpg":
			_, _ = w.Write(jpegFor('3'))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		ParseRetries:      0,
		ParseRetryBackoff: time.Millisecond,
		ParseInterval:     time.Hour,
		ParseTimeout:      5 * time.Second,
		StoreRPS:          1000,
	}
	hc, err := httpclient.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	b := &Bot{
		hc:       hc,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		cdnHosts: []string{"127.0.0.1:1"}, // unreachable host; must NOT be used for non-komissionki stores
	}

	urls := []string{srv.URL + "/0.jpg", srv.URL + "/1.jpg", srv.URL + "/2.jpg", srv.URL + "/3.jpg"}
	got := b.fetchOfferJPEGs(context.Background(), "other-store", urls)
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3", len(got))
	}
	wantTags := []byte{'0', '2', '3'}
	for i, tag := range wantTags {
		if !bytes.Equal(got[i], jpegFor(tag)) {
			t.Errorf("got[%d] = %x, want tag %q", i, got[i], tag)
		}
	}
}

func TestDoWithRetryAfter(t *testing.T) {
	var slept []time.Duration
	fakeSleep := func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}

	// Succeeds after 2 retries and caps RetryAfter at 30s.
	calls := 0
	err := doWithRetryAfter(context.Background(), fakeSleep, func() error {
		calls++
		if calls == 1 {
			return &telegoapi.Error{ErrorCode: 429, Parameters: &telegoapi.ResponseParameters{RetryAfter: 5}}
		}
		if calls == 2 {
			return &telegoapi.Error{ErrorCode: 429, Parameters: &telegoapi.ResponseParameters{RetryAfter: 120}}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
	if len(slept) != 2 || slept[0] != 5*time.Second || slept[1] != maxRetryAfter {
		t.Fatalf("slept = %v, want [5s 30s]", slept)
	}

	// Non-429 error is not retried.
	slept = nil
	calls = 0
	non429 := &telegoapi.Error{ErrorCode: 400, Description: "bad request"}
	err = doWithRetryAfter(context.Background(), fakeSleep, func() error {
		calls++
		return non429
	})
	if !errors.Is(err, non429) || calls != 1 || len(slept) != 0 {
		t.Fatalf("non-429: err=%v calls=%d slept=%v", err, calls, slept)
	}

	// Respects context cancellation during sleep.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = doWithRetryAfter(ctx, sleepWithContext, func() error {
		return &telegoapi.Error{ErrorCode: 429, Parameters: &telegoapi.ResponseParameters{RetryAfter: 10}}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}
