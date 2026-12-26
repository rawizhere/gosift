package repo

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rawizhere/gosift/internal/db"
	"github.com/rawizhere/gosift/internal/models"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	sqlDB, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return NewStore(sqlDB)
}

func TestCheckOfferAndMarkSent(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// first sighting notifies without marking sent
	ok, prev, err := s.CheckOffer(ctx, 1, "komissionki|barcode-1", "1000")
	if err != nil || !ok || prev != nil {
		t.Fatalf("first sighting: ok=%v prev=%v err=%v", ok, prev, err)
	}
	// before MarkOfferSent, still notifies (at-least-once recovery)
	ok, prev, err = s.CheckOffer(ctx, 1, "komissionki|barcode-1", "1000")
	if err != nil || !ok || prev != nil {
		t.Fatalf("retry before mark: ok=%v prev=%v err=%v", ok, prev, err)
	}
	if err := s.MarkOfferSent(ctx, 1, "komissionki|barcode-1", "1000"); err != nil {
		t.Fatalf("mark sent: %v", err)
	}

	// same price does not notify
	ok, _, err = s.CheckOffer(ctx, 1, "komissionki|barcode-1", "1000")
	if err != nil || ok {
		t.Fatalf("same price: ok=%v err=%v", ok, err)
	}

	// price drop notifies with previous price and keeps baseline until marked
	ok, prev, err = s.CheckOffer(ctx, 1, "komissionki|barcode-1", "900")
	if err != nil || !ok || prev == nil || prev.String() != "1000" {
		t.Fatalf("price drop: ok=%v prev=%v err=%v", ok, prev, err)
	}
	if err := s.MarkOfferSent(ctx, 1, "komissionki|barcode-1", "900"); err != nil {
		t.Fatalf("mark drop sent: %v", err)
	}

	// price increase does not notify but updates baseline
	ok, _, err = s.CheckOffer(ctx, 1, "komissionki|barcode-1", "1200")
	if err != nil || ok {
		t.Fatalf("price increase: ok=%v err=%v", ok, err)
	}

	// drop below the increased price notifies again
	ok, prev, err = s.CheckOffer(ctx, 1, "komissionki|barcode-1", "1100")
	if err != nil || !ok || prev == nil || prev.String() != "1200" {
		t.Fatalf("drop after increase: ok=%v prev=%v err=%v", ok, prev, err)
	}
	if err := s.MarkOfferSent(ctx, 1, "komissionki|barcode-1", "1100"); err != nil {
		t.Fatalf("mark drop2 sent: %v", err)
	}

	// other chat and offer stay independent
	ok, _, err = s.CheckOffer(ctx, 2, "komissionki|barcode-1", "1000")
	if err != nil || !ok {
		t.Fatalf("other chat: ok=%v err=%v", ok, err)
	}
	ok, _, err = s.CheckOffer(ctx, 1, "komissionki|barcode-2", "1000")
	if err != nil || !ok {
		t.Fatalf("other offer: ok=%v err=%v", ok, err)
	}
}

func TestCreateRuleEnsuresUserWithForeignKeys(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	err := s.CreateRule(ctx, models.Rule{
		UserID:  42,
		ChatID:  42,
		Store:   "komissionki",
		Query:   "iphone",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("create rule without prior CreateUser: %v", err)
	}
	rules, err := s.ListRulesByUser(ctx, 42)
	if err != nil || len(rules) != 1 {
		t.Fatalf("list rules: len=%d err=%v", len(rules), err)
	}
}

func TestMissingRuleReturnsErrNoRows(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.DeleteRule(ctx, 999, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("delete missing rule: err=%v, want sql.ErrNoRows", err)
	}
	if err := s.SetRuleEnabled(ctx, 999, 1, false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("toggle missing rule: err=%v, want sql.ErrNoRows", err)
	}
}

func TestOutboxCheckpointsAndRetention(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	offer := models.Offer{Key: "k1", Store: "komissionki", Title: "Mac", Price: decimal.NewFromInt(1500), URL: "https://x/1"}
	if err := s.EnqueuePending(ctx, 10, "komissionki|k1", offer); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	due, err := s.ListDuePending(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(due) != 1 || due[0].Offer.Title != "Mac" {
		t.Fatalf("list due: %+v err=%v", due, err)
	}
	// Delay moves the item into the future.
	if err := s.DelayPending(ctx, 10, "komissionki|k1", time.Now().Add(10*time.Minute)); err != nil {
		t.Fatalf("delay: %v", err)
	}
	due, err = s.ListDuePending(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("expected 0 due after delay, got %d err=%v", len(due), err)
	}
	// Re-enqueuing the same price preserves backoff.
	if err := s.EnqueuePending(ctx, 10, "komissionki|k1", offer); err != nil {
		t.Fatalf("re-enqueue same price: %v", err)
	}
	due, err = s.ListDuePending(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("expected 0 due after same-price re-enqueue, got %d err=%v", len(due), err)
	}
	// Ack marks sent and removes from outbox atomically.
	if err := s.AckPending(ctx, 10, "komissionki|k1", "1500"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	ok, _, err := s.CheckOffer(ctx, 10, "komissionki|k1", "1500")
	if err != nil || ok {
		t.Fatalf("expected already sent after ack: ok=%v err=%v", ok, err)
	}
	// Rebound above baseline clears stale pending drop.
	drop := models.Offer{Key: "k1", Store: "komissionki", Title: "Mac", Price: decimal.NewFromInt(1200), URL: "https://x/1"}
	if err := s.EnqueuePending(ctx, 10, "komissionki|k1", drop); err != nil {
		t.Fatalf("enqueue drop: %v", err)
	}
	if notify, _, err := s.CheckOffer(ctx, 10, "komissionki|k1", "1600"); err != nil || notify {
		t.Fatalf("rebound check: notify=%v err=%v", notify, err)
	}
	due, err = s.ListDuePending(ctx, time.Now().Add(time.Minute), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("expected stale pending drop cleared on rebound, got %d err=%v", len(due), err)
	}
	// Checkpoint round trip.
	wm := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	if err := s.SetScanCheckpoint(ctx, "scope-a", wm); err != nil {
		t.Fatalf("set checkpoint: %v", err)
	}
	got, found, err := s.GetScanCheckpoint(ctx, "scope-a")
	if err != nil || !found || !got.Equal(wm) {
		t.Fatalf("get checkpoint: got=%v found=%v err=%v", got, found, err)
	}
	// Prune removes only rows older than cutoff.
	deleted, err := s.PruneSentOffers(ctx, time.Now().Add(-time.Hour), 10)
	if err != nil || deleted != 0 {
		t.Fatalf("prune recent: deleted=%d err=%v", deleted, err)
	}
	deleted, err = s.PruneSentOffers(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || deleted != 1 {
		t.Fatalf("prune old: deleted=%d err=%v", deleted, err)
	}
}

func TestDialogStateIsolationAndTTL(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.UpsertDialogState(ctx, -100, 1, "add.query", `{"store":"a"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDialogState(ctx, -100, 2, "add.city", `{"store":"b"}`); err != nil {
		t.Fatal(err)
	}
	st1, _, err := s.GetDialogState(ctx, -100, 1)
	if err != nil || st1 != "add.query" {
		t.Fatalf("user 1 state: %q err=%v", st1, err)
	}
	st2, _, err := s.GetDialogState(ctx, -100, 2)
	if err != nil || st2 != "add.city" {
		t.Fatalf("user 2 state: %q err=%v", st2, err)
	}
	// Backdate user 1 dialog beyond TTL.
	if _, err := s.db.ExecContext(ctx, `UPDATE dialog_state SET updated_at = datetime('now', '-2 hours') WHERE chat_id = -100 AND user_id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetDialogState(ctx, -100, 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired dialog: err=%v, want sql.ErrNoRows", err)
	}
}

func TestFileBackedMigrationsAndChatScoping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gosift.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("open file db: %v", err)
	}
	defer func() { _ = sqlDB.Close() }()
	s := NewStore(sqlDB)
	ctx := context.Background()
	if err := s.CreateRule(ctx, models.Rule{UserID: 1, ChatID: 1, Store: "komissionki", Query: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRule(ctx, models.Rule{UserID: 1, ChatID: -200, Store: "komissionki", Query: "group"}); err != nil {
		t.Fatal(err)
	}
	rules, err := s.ListRulesByUserInChat(ctx, 1, -200)
	if err != nil || len(rules) != 1 || rules[0].Query != "group" {
		t.Fatalf("group rules: %+v err=%v", rules, err)
	}
}
