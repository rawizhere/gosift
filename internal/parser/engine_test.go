package parser

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rawizhere/gosift/internal/config"
	"github.com/rawizhere/gosift/internal/db"
	"github.com/rawizhere/gosift/internal/models"
	"github.com/rawizhere/gosift/internal/repo"
)

type fakeParser struct {
	name   string
	calls  int
	since  time.Time
	err    error
	offers []models.Offer
}

func (f *fakeParser) Name() string { return f.name }

func (f *fakeParser) Search(_ context.Context, _ models.Rule, opts SearchOptions) ([]models.Offer, error) {
	f.calls++
	f.since = opts.Since
	return f.offers, f.err
}

func (f *fakeParser) Categories(_ context.Context) ([]models.Category, error) {
	return nil, nil
}

type fakeSender struct {
	sent       []models.Offer
	alertCount int
	failAfter  *int
}

func (s *fakeSender) SendCards(_ context.Context, _ int64, offers []models.Offer) ([]models.Offer, error) {
	var err error
	if s.failAfter != nil {
		offers = offers[:*s.failAfter]
		err = errors.New("failed")
	}
	s.sent = append(s.sent, offers...)
	return offers, err
}

func (s *fakeSender) SendAlert(_ context.Context, _ int64, _ string, _ error) error {
	s.alertCount++
	return nil
}

func newTestEngine(t *testing.T, p Parser) (*Engine, *fakeSender, *repo.Store) {
	t.Helper()
	sqlDB, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	store := repo.NewStore(sqlDB)
	reg := Registry{p.Name(): p}
	sender := &fakeSender{}
	cfg := &config.Config{StoreEnabled: true, ParseInterval: time.Minute, NotifyAlertInterval: 1e9}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewEngine(store, reg, sender, cfg, log), sender, store
}

func addRule(t *testing.T, store *repo.Store) models.Rule {
	t.Helper()
	if err := store.CreateUser(context.Background(), models.User{UserID: 1, ChatID: 1}); err != nil {
		t.Fatal(err)
	}
	r := models.Rule{UserID: 1, ChatID: 1, Store: "komissionki", Query: "macbook pro", Enabled: true}
	if err := store.CreateRule(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	rules, err := store.ListEnabledRules(context.Background())
	if err != nil || len(rules) != 1 {
		t.Fatalf("list rules: %v (%d)", err, len(rules))
	}
	return rules[0]
}

func offerWithPrice(key string, price int64) models.Offer {
	return models.Offer{Key: key, Store: "komissionki", Title: "MacBook Pro", Price: decimal.NewFromInt(price), URL: "https://x/" + key}
}

func TestEngineSendsOnlyNewAndPriceDrops(t *testing.T) {
	fp := &fakeParser{name: "komissionki"}
	engine, sender, store := newTestEngine(t, fp)
	ctx := context.Background()
	addRule(t, store)

	// cycle 1: two new offers send both
	fp.offers = []models.Offer{offerWithPrice("b1", 1000), offerWithPrice("b2", 2000)}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("cycle 1: sent %d, want 2", len(sender.sent))
	}

	// cycle 2: same listings send nothing
	fp.offers = []models.Offer{offerWithPrice("b1", 1000), offerWithPrice("b2", 2000)}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("cycle 2: sent %d, want still 2 (no resend)", len(sender.sent))
	}

	// cycle 3: price drop and new offer send
	fp.offers = []models.Offer{
		offerWithPrice("b1", 1000), // unchanged -> no resend
		offerWithPrice("b2", 1500), // dropped 2000 -> send
		offerWithPrice("b3", 500),  // new -> send
	}
	if err := engine.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if old := sender.sent[len(sender.sent)-1].OldPrice; old == nil || !old.Equal(decimal.NewFromInt(2000)) {
		t.Fatalf("drop baseline = %v", old)
	}
	got := map[string]bool{}
	for _, o := range sender.sent {
		got[o.Key] = true
	}
	if len(sender.sent) != 4 || !got["b2"] || !got["b3"] {
		t.Fatalf("cycle 3: sent keys = %v", mapKeys(sender.sent))
	}
}

// mapKeys returns the keys of all captured sends.
func mapKeys(offers []models.Offer) []string {
	keys := make([]string, 0, len(offers))
	for _, o := range offers {
		keys = append(keys, o.Key)
	}
	return keys
}

func TestMatchesSearchesDescription(t *testing.T) {
	rule := models.Rule{Query: "iphone -трещина"}

	// positive word only in the description
	o := models.Offer{Title: "Apple iPhone Air 12/256", Description: "в комплекте коробка, чехол"}
	if !compileMatcher(rule)(o) {
		t.Errorf("expected match via description")
	}
	// negative word only in the description rejects
	o2 := models.Offer{Title: "Apple iPhone Air 12/256", Description: "на корпусе трещина"}
	if compileMatcher(rule)(o2) {
		t.Errorf("expected rejection via description")
	}
	// no match
	o3 := models.Offer{Title: "Ноутбук Lenovo", Description: "б/у"}
	if compileMatcher(rule)(o3) {
		t.Errorf("expected no match")
	}
}

func TestMatchesTitleAndPrice(t *testing.T) {
	min := decimal.NewFromInt(1000)
	rule := models.Rule{Query: "macbook pro", MinPrice: &min}
	o := models.Offer{Title: "MacBook Pro 2019", Price: decimal.NewFromInt(1500)}
	if !compileMatcher(rule)(o) {
		t.Errorf("expected match")
	}
	o2 := models.Offer{Title: "MacBook Pro 2019", Price: decimal.NewFromInt(900)}
	if compileMatcher(rule)(o2) {
		t.Errorf("expected price rejection")
	}
}

func TestMatchesWordsAnyOrderAnyCase(t *testing.T) {
	cases := []struct {
		query, title string
		want         bool
	}{
		{"MacBook Pro", "MacBook Pro 16 2019", true},
		{"macbook pro 14 m5", "Apple MacBook Pro 14 (M5)", true},
		{"ноутбук macbook", "Ноутбук  Apple MacBook Pro m5", true},
		{"pixel 9 pro xl", "Google Pixel 9 Pro XL 16/1 ТБ", true},
		{"pixel 9 pro xl", "Google Pixel 11 Pro XL 16/1 ТБ", false},
		{"", "что угодно", true},
	}
	for _, c := range cases {
		if got := compileMatcher(models.Rule{Query: c.query})(models.Offer{Title: c.title}); got != c.want {
			t.Errorf("matches(%q, %q) = %v, want %v", c.query, c.title, got, c.want)
		}
	}
}

func TestSplitQuery(t *testing.T) {
	pos, neg := splitQuery("  MacBook Pro  -neo  -Трещина -")
	if strings.Join(pos, " ") != "macbook pro" {
		t.Errorf("pos = %q", pos)
	}
	if len(neg) != 2 || neg[0] != "neo" || neg[1] != "трещина" {
		t.Errorf("neg = %v", neg)
	}
}

func TestDeliveryRecovery(t *testing.T) {
	for _, n := range []int{0, 1} {
		fp := &fakeParser{name: "komissionki", offers: []models.Offer{offerWithPrice("a", 1), offerWithPrice("b", 2)}}
		e, s, store := newTestEngine(t, fp)
		addRule(t, store)
		s.failAfter = &n
		if err := e.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(s.sent) != n {
			t.Fatal(mapKeys(s.sent))
		}
		ctx := t.Context()
		// The same scan must not reset a pending offer's retry delay.
		s.failAfter = nil
		if err := e.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if len(s.sent) != n {
			t.Fatalf("retried during backoff: %v", mapKeys(s.sent))
		}
		if due, err := store.ListDuePending(ctx, time.Now().Add(4*time.Minute), 200); err != nil || len(due) != 0 {
			t.Fatalf("early retry: %v %v", due, err)
		}
		pending, err := store.ListDuePending(ctx, time.Now().Add(6*time.Minute), 200)
		if err != nil || len(pending) != 2-n {
			t.Fatalf("pending=%v err=%v", pending, err)
		}
		for _, item := range pending {
			if item.Attempts != 1 {
				t.Fatalf("attempts=%d", item.Attempts)
			}
			if err := store.DelayPending(ctx, item.ChatID, item.OfferKey, time.Now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		fp.offers = nil
		fp.err = errors.New("store offline")
		e = NewEngine(store, e.registry, s, e.cfg, e.log)
		if err := e.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(mapKeys(s.sent), ","); got != "a,b" {
			t.Fatalf("after %d delivered: %s", n, got)
		}
	}
}

func TestSharedScan(t *testing.T) {
	fp := &fakeParser{name: "komissionki", offers: []models.Offer{offerWithPrice("a", 1)}}
	e, s, store := newTestEngine(t, fp)
	r := addRule(t, store)
	r.Query = "macbook"
	if err := store.CreateRule(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.ChatID = 2
	if err := store.CreateRule(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if err := e.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fp.calls != 1 || len(s.sent) != 2 {
		t.Fatalf("searches=%d delivered=%d", fp.calls, len(s.sent))
	}
}

func TestCityFilter(t *testing.T) {
	m := compileMatcher(models.Rule{City: " Ростов "})
	for _, city := range []string{"", "Ростов-на-Дону", "   "} {
		if m(models.Offer{City: city}) {
			t.Errorf("matched %q", city)
		}
	}
	if !m(models.Offer{City: "ростов"}) {
		t.Fatal("city case mismatch")
	}
}

func TestCancelledSearchDoesNotAlert(t *testing.T) {
	fp := &fakeParser{name: "komissionki", err: context.Canceled}
	e, s, store := newTestEngine(t, fp)
	r := addRule(t, store)
	e.fails[r.ID] = consecutiveFailures - 1
	if err := e.RunOnce(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if s.alertCount != 0 || e.fails[r.ID] != consecutiveFailures-1 {
		t.Fatal("cancellation counted as failure")
	}
}

func TestScanCheckpoint(t *testing.T) {
	ctx := t.Context()
	fp := &fakeParser{name: "komissionki"}
	e, _, store := newTestEngine(t, fp)
	rule := addRule(t, store)
	scope := groupRules([]models.Rule{rule})[0].scope
	e.cfg.ParseInterval = 15 * time.Minute
	start := time.Now()
	if err := e.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	first, ok, err := store.GetScanCheckpoint(ctx, scope)
	if err != nil || !ok || first.Before(start) || !fp.since.Equal(first.Add(-30*time.Minute)) {
		t.Fatalf("checkpoint=%v since=%v err=%v", first, fp.since, err)
	}
	fp.err = errors.New("offline")
	if err := e.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	second, ok, err := store.GetScanCheckpoint(ctx, scope)
	if err != nil || !ok || !second.Equal(first) || !fp.since.Equal(first.Add(-2*time.Minute)) {
		t.Fatalf("checkpoint=%v since=%v err=%v", second, fp.since, err)
	}
	fp.err = nil
	if err := e.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	third, ok, err := store.GetScanCheckpoint(ctx, scope)
	if err != nil || !ok || !third.After(first) {
		t.Fatalf("checkpoint=%v err=%v", third, err)
	}
}

func TestPruneSentHistory(t *testing.T) {
	ctx := t.Context()
	sqlDB, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	_, err = sqlDB.ExecContext(ctx, `INSERT INTO sent_offers(chat_id,offer_key,last_price,last_seen_at) VALUES (1,'old','10',datetime('now','-31 days')), (1,'recent','10',datetime('now','-29 days'))`)
	if err != nil {
		t.Fatal(err)
	}
	store := repo.NewStore(sqlDB)
	e := NewEngine(store, nil, &fakeSender{}, &config.Config{}, slog.Default())
	if err := e.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"old", "recent"} {
		notify, _, err := store.CheckOffer(ctx, 1, key, "10")
		if err != nil || notify != (key == "old") {
			t.Fatalf("key=%s notify=%v err=%v", key, notify, err)
		}
	}
}

func TestInactiveStore(t *testing.T) {
	fp := &fakeParser{name: "komissionki"}
	e, s, store := newTestEngine(t, fp)
	addRule(t, store)
	e.cfg.StoreEnabled = false
	for range consecutiveFailures {
		if err := e.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	e.cfg.StoreEnabled = true
	e.registry = nil
	for range consecutiveFailures {
		if err := e.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if fp.calls != 0 || s.alertCount != 0 || len(e.fails) != 0 {
		t.Fatal("inactive store was scanned or alerted")
	}
}

func TestPendingBackoff(t *testing.T) {
	for attempts, want := range map[int64]time.Duration{0: 5 * time.Minute, 1: 10 * time.Minute, 6: 320 * time.Minute, 7: 6 * time.Hour, 100: 6 * time.Hour} {
		if got := pendingBackoff(attempts); got != want {
			t.Errorf("attempt %d: got %v want %v", attempts, got, want)
		}
	}
}
