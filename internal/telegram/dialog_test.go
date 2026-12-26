package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mymmrac/telego"

	"github.com/rawizhere/gosift/internal/db"
	"github.com/rawizhere/gosift/internal/models"
	"github.com/rawizhere/gosift/internal/parser"
	"github.com/rawizhere/gosift/internal/repo"
)

type fakeParser struct {
	name     string
	cats     []models.Category
	catCalls int
}

func (f *fakeParser) Name() string { return f.name }

func (f *fakeParser) Search(_ context.Context, _ models.Rule, _ parser.SearchOptions) ([]models.Offer, error) {
	return nil, nil
}

func (f *fakeParser) Categories(_ context.Context) ([]models.Category, error) {
	f.catCalls++
	return f.cats, nil
}

type sentRecorder struct {
	mu    sync.Mutex
	texts []string
}

func (r *sentRecorder) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.texts) == 0 {
		return ""
	}
	return r.texts[len(r.texts)-1]
}

func newTestBot(t *testing.T, fp *fakeParser, allowed map[int64]bool) (*Bot, *repo.Store, *sentRecorder) {
	t.Helper()
	rec := &sentRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var payload struct {
				Text string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			rec.mu.Lock()
			rec.texts = append(rec.texts, payload.Text)
			rec.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	t.Cleanup(srv.Close)

	sqlDB, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	store := repo.NewStore(sqlDB)

	const testToken = "1234567890:ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghi"
	tbot, err := telego.NewBot(testToken,
		telego.WithAPIServer(srv.URL),
		telego.WithHTTPClient(srv.Client()),
		telego.WithLogger(slogAdapter{log: slog.New(slog.NewTextHandler(io.Discard, nil)), token: testToken}),
	)
	if err != nil {
		t.Fatal(err)
	}
	reg := parser.Registry{}
	if fp != nil {
		reg[fp.Name()] = fp
	}
	b := &Bot{
		bot:     tbot,
		repo:    store,
		parser:  reg,
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		allowed: allowed,
		stores:  reg.Names(),
	}
	return b, store, rec
}

func TestSlogAdapterRedactsTokenAndSkipsDisabledLevels(t *testing.T) {
	var buf bytes.Buffer
	token := "999999:SECRET_BOT_TOKEN"
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError}))
	adapter := slogAdapter{log: logger, token: token}

	adapter.Debugf("POST https://api.telegram.org/bot%s/getUpdates", token)
	if buf.Len() != 0 {
		t.Fatalf("expected disabled debug log to produce no output, got %q", buf.String())
	}

	adapter.Errorf("request failed: https://api.telegram.org/bot%s/sendMessage", token)
	out := buf.String()
	if strings.Contains(out, token) {
		t.Fatalf("token leaked in log output: %q", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in log output: %q", out)
	}
}

func TestValidAndNormalizePrice(t *testing.T) {
	cases := []struct {
		in        string
		wantValid bool
		wantNorm  string
	}{
		{"0", true, ""},
		{"0.00", true, ""},
		{"0,0", true, ""},
		{"10000", true, "10000"},
		{"10 000", true, "10000"},
		{" 10 000,50 ", true, "10000.5"},
		{"-100", false, ""},
		{"NaN", false, ""},
		{"Inf", false, ""},
		{"+Inf", false, ""},
		{"", false, ""},
		{"abc", false, ""},
	}
	for _, tc := range cases {
		if got := validPrice(tc.in); got != tc.wantValid {
			t.Errorf("validPrice(%q) = %v, want %v", tc.in, got, tc.wantValid)
		}
		if got := normalizePrice(tc.in); got != tc.wantNorm {
			t.Errorf("normalizePrice(%q) = %q, want %q", tc.in, got, tc.wantNorm)
		}
	}
}

func TestMalformedCallbackAndNilGuardsNoPanic(t *testing.T) {
	b, _, _ := newTestBot(t, nil, map[int64]bool{1: true})
	ctx := context.Background()

	b.handle(ctx, telego.Update{Message: &telego.Message{Text: "/start"}})
	b.handle(ctx, telego.Update{CallbackQuery: &telego.CallbackQuery{ID: "1", From: telego.User{ID: 1}, Data: "menu:add"}})
	b.handleMessage(ctx, nil)
	b.handleCallback(ctx, nil)

	payloads := []string{
		"",
		"menu",
		"store",
		"category",
		"category:pick",
		"category:parent",
		"query",
		"city",
		"confirm",
		"edit",
		"edit:rule",
		"edit:field",
	}
	for _, data := range payloads {
		cb := &telego.CallbackQuery{
			ID:      "cb1",
			From:    telego.User{ID: 1},
			Data:    data,
			Message: &telego.Message{Chat: telego.Chat{ID: 100}},
		}
		b.handleCallback(ctx, cb)
	}
}

func TestEditCategoryFlow(t *testing.T) {
	fp := &fakeParser{
		name: "komissionki",
		cats: []models.Category{
			{ID: 37, Title: "Компьютерная техника", ExtCode: "comp", HasChildren: true},
			{ID: 45, Title: "Ноутбуки", ExtCode: "laptop", ParentExtCode: "comp"},
		},
	}
	b, store, _ := newTestBot(t, fp, map[int64]bool{1: true})
	ctx := context.Background()

	if err := store.CreateRule(ctx, models.Rule{
		UserID:  1,
		ChatID:  100,
		Store:   "komissionki",
		Query:   "macbook",
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	sendCB := func(data string) {
		b.handleCallback(ctx, &telego.CallbackQuery{
			ID:      "cb",
			From:    telego.User{ID: 1},
			Data:    data,
			Message: &telego.Message{Chat: telego.Chat{ID: 100}},
		})
	}

	sendCB("edit:rule:1")
	sendCB("edit:field:category")
	state, _, err := store.GetDialogState(ctx, 100, 1)
	if err != nil || state != "edit.category" {
		t.Fatalf("state after edit:field:category = %q, err=%v", state, err)
	}
	if fp.catCalls != 1 {
		t.Fatalf("catCalls = %d, want 1", fp.catCalls)
	}

	sendCB("category:pick:37")
	state, _, err = store.GetDialogState(ctx, 100, 1)
	if err != nil || state != "edit.category" {
		t.Fatalf("state after parent drill-down = %q, want edit.category", state)
	}
	if fp.catCalls != 2 {
		t.Fatalf("catCalls after parent drill-down = %d, want 2", fp.catCalls)
	}

	sendCB("category:pick:45")
	updated, err := store.GetRule(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Category != "child:45:Ноутбуки" {
		t.Fatalf("updated category = %q, want child:45:Ноутбуки", updated.Category)
	}
}

func TestDialogIsolationInGroupChat(t *testing.T) {
	fp := &fakeParser{name: "komissionki"}
	b, store, _ := newTestBot(t, fp, map[int64]bool{1: true, 2: true})
	ctx := context.Background()
	const groupChat int64 = -1001

	b.setDialog(ctx, groupChat, 1, "add.query", dialogData{Store: "komissionki"})
	b.setDialog(ctx, groupChat, 2, "add.city", dialogData{Store: "komissionki", Query: "iphone"})

	// User 1 submits a query; user 2's dialog state must remain untouched.
	b.handleMessage(ctx, &telego.Message{
		From: &telego.User{ID: 1},
		Chat: telego.Chat{ID: groupChat},
		Text: "macbook",
	})

	s1, raw1, err := store.GetDialogState(ctx, groupChat, 1)
	if err != nil || s1 != "add.city" || !strings.Contains(raw1, "macbook") {
		t.Fatalf("user 1 state = %q raw=%q err=%v", s1, raw1, err)
	}
	s2, raw2, err := store.GetDialogState(ctx, groupChat, 2)
	if err != nil || s2 != "add.city" || !strings.Contains(raw2, "iphone") {
		t.Fatalf("user 2 state corrupted: %q raw=%q err=%v", s2, raw2, err)
	}
}

func TestCmdListScopedToChat(t *testing.T) {
	b, store, rec := newTestBot(t, nil, map[int64]bool{1: true})
	ctx := context.Background()

	if err := store.CreateRule(ctx, models.Rule{UserID: 1, ChatID: 100, Store: "komissionki", Query: "public-item", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRule(ctx, models.Rule{UserID: 1, ChatID: 200, Store: "komissionki", Query: "private-secret", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	b.handleMessage(ctx, &telego.Message{
		From: &telego.User{ID: 1},
		Chat: telego.Chat{ID: 100},
		Text: "/list",
	})

	got := rec.last()
	if !strings.Contains(got, "public-item") {
		t.Fatalf("expected public-item in chat 100 list, got %q", got)
	}
	if strings.Contains(got, "private-secret") {
		t.Fatalf("private rule from chat 200 leaked into chat 100: %q", got)
	}
}

func TestQueryAllCallback(t *testing.T) {
	b, store, _ := newTestBot(t, nil, map[int64]bool{1: true})
	ctx := context.Background()

	// Ignored when not in add.query state.
	b.setDialog(ctx, 100, 1, "add.store", dialogData{Store: "komissionki"})
	b.handleCallback(ctx, &telego.CallbackQuery{
		ID:      "cb1",
		From:    telego.User{ID: 1},
		Data:    "query:all",
		Message: &telego.Message{Chat: telego.Chat{ID: 100}},
	})
	state, _, err := store.GetDialogState(ctx, 100, 1)
	if err != nil || state != "add.store" {
		t.Fatalf("state changed outside add.query: %q err=%v", state, err)
	}

	// Advances add.query -> add.city with empty Query.
	b.setDialog(ctx, 100, 1, "add.query", dialogData{Store: "komissionki", Category: "Ноутбуки", CategoryID: 45, Query: "stale"})
	b.handleCallback(ctx, &telego.CallbackQuery{
		ID:      "cb2",
		From:    telego.User{ID: 1},
		Data:    "query:all",
		Message: &telego.Message{Chat: telego.Chat{ID: 100}},
	})
	state, raw, err := store.GetDialogState(ctx, 100, 1)
	if err != nil || state != "add.city" {
		t.Fatalf("state = %q, want add.city (err=%v)", state, err)
	}
	var d dialogData
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	if d.Query != "" {
		t.Fatalf("d.Query = %q, want empty", d.Query)
	}
}
