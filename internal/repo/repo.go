package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rawizhere/gosift/internal/models"
)

const (
	sqliteTimeLayout = "2006-01-02 15:04:05"
	dialogTTL        = time.Hour
)

type PendingItem struct {
	ChatID   int64
	OfferKey string
	Price    string
	Offer    models.Offer
	Attempts int64
}

type Store struct {
	db *sql.DB
	q  *Queries
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db, q: New(db)}
}

func (s *Store) CreateUser(ctx context.Context, u models.User) error {
	return s.q.CreateUser(ctx, CreateUserParams{
		UserID:    u.UserID,
		Username:  sql.NullString{String: u.Username, Valid: u.Username != ""},
		FirstName: sql.NullString{String: u.FirstName, Valid: u.FirstName != ""},
		ChatID:    u.ChatID,
	})
}

func (s *Store) CreateRule(ctx context.Context, r models.Rule) error {
	// Ensure the parent user row exists when foreign_keys is enabled (e.g. /add before /start).
	if err := s.q.CreateUser(ctx, CreateUserParams{
		UserID: r.UserID,
		ChatID: r.ChatID,
	}); err != nil {
		return err
	}
	return s.q.CreateRule(ctx, CreateRuleParams{
		UserID:   r.UserID,
		ChatID:   r.ChatID,
		Store:    r.Store,
		Query:    r.Query,
		Category: r.Category,
		City:     r.City,
		MinPrice: decString(r.MinPrice),
		MaxPrice: decString(r.MaxPrice),
	})
}

func (s *Store) ListRulesByUser(ctx context.Context, userID int64) ([]models.Rule, error) {
	rows, err := s.q.ListRulesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return toRules(rows), nil
}

func (s *Store) ListRulesByUserInChat(ctx context.Context, userID, chatID int64) ([]models.Rule, error) {
	rows, err := s.q.ListRulesByUserInChat(ctx, ListRulesByUserInChatParams{UserID: userID, ChatID: chatID})
	if err != nil {
		return nil, err
	}
	return toRules(rows), nil
}

func (s *Store) ListEnabledRules(ctx context.Context) ([]models.Rule, error) {
	rows, err := s.q.ListEnabledRules(ctx)
	if err != nil {
		return nil, err
	}
	return toRules(rows), nil
}

func (s *Store) GetRule(ctx context.Context, id, userID int64) (models.Rule, error) {
	r, err := s.q.GetRule(ctx, GetRuleParams{ID: id, UserID: userID})
	if err != nil {
		return models.Rule{}, err
	}
	return toRule(r), nil
}

func (s *Store) UpdateRule(ctx context.Context, r models.Rule) error {
	return s.q.UpdateRule(ctx, UpdateRuleParams{
		Query:    r.Query,
		Category: r.Category,
		City:     r.City,
		MinPrice: decString(r.MinPrice),
		MaxPrice: decString(r.MaxPrice),
		ID:       r.ID,
		UserID:   r.UserID,
	})
}

func (s *Store) SetRuleEnabled(ctx context.Context, id, userID int64, enabled bool) error {
	rows, err := s.q.SetRuleEnabled(ctx, SetRuleEnabledParams{
		Enabled: boolInt(enabled),
		ID:      id,
		UserID:  userID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) DeleteRule(ctx context.Context, id, userID int64) error {
	rows, err := s.q.DeleteRule(ctx, DeleteRuleParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) UpsertDialogState(ctx context.Context, chatID, userID int64, state, data string) error {
	return s.q.UpsertDialogState(ctx, UpsertDialogStateParams{
		ChatID: chatID,
		UserID: userID,
		State:  state,
		Data:   sql.NullString{String: data, Valid: data != ""},
	})
}

func (s *Store) GetDialogState(ctx context.Context, chatID, userID int64) (string, string, error) {
	d, err := s.q.GetDialogState(ctx, GetDialogStateParams{ChatID: chatID, UserID: userID})
	if err != nil {
		return "", "", err
	}
	if updatedAt, err := time.Parse(sqliteTimeLayout, d.UpdatedAt); err == nil && time.Since(updatedAt.UTC()) > dialogTTL {
		_ = s.q.DeleteDialogState(ctx, DeleteDialogStateParams{ChatID: chatID, UserID: userID})
		return "", "", sql.ErrNoRows
	}
	return d.State, d.Data.String, nil
}

func (s *Store) DeleteDialogState(ctx context.Context, chatID, userID int64) error {
	return s.q.DeleteDialogState(ctx, DeleteDialogStateParams{ChatID: chatID, UserID: userID})
}

// CheckOffer reports whether an offer is new or dropped in price without marking it sent.
// Unchanged sightings refresh last_seen_at; price increases update last_price immediately
// so a later drop below the higher price triggers an alert.
func (s *Store) CheckOffer(ctx context.Context, chatID int64, key, price string) (notify bool, prevPrice *decimal.Decimal, err error) {
	last, err := s.q.GetSentOffer(ctx, GetSentOfferParams{ChatID: chatID, OfferKey: key})
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	newPrice, err := decimal.NewFromString(price)
	if err != nil {
		return false, nil, fmt.Errorf("parse offer price %q: %w", price, err)
	}
	oldPrice, err := decimal.NewFromString(last)
	if err != nil {
		return false, nil, fmt.Errorf("parse stored price %q: %w", last, err)
	}
	if newPrice.Equal(oldPrice) {
		_ = s.q.TouchSentOffer(ctx, TouchSentOfferParams{ChatID: chatID, OfferKey: key})
		return false, nil, nil
	}
	if newPrice.GreaterThan(oldPrice) {
		_ = s.q.DeletePendingNotification(ctx, DeletePendingNotificationParams{ChatID: chatID, OfferKey: key})
		return false, nil, s.q.UpsertSentOffer(ctx, UpsertSentOfferParams{
			ChatID:    chatID,
			OfferKey:  key,
			LastPrice: price,
		})
	}
	return true, &oldPrice, nil
}

// MarkOfferSent records that an offer at the given price was delivered.
func (s *Store) MarkOfferSent(ctx context.Context, chatID int64, key, price string) error {
	return s.q.UpsertSentOffer(ctx, UpsertSentOfferParams{
		ChatID:    chatID,
		OfferKey:  key,
		LastPrice: price,
	})
}

// EnqueuePending persists an offer in the durable outbox until Telegram accepts it.
func (s *Store) EnqueuePending(ctx context.Context, chatID int64, key string, offer models.Offer) error {
	raw, err := json.Marshal(offer)
	if err != nil {
		return fmt.Errorf("marshal offer: %w", err)
	}
	return s.q.UpsertPendingNotification(ctx, UpsertPendingNotificationParams{
		ChatID:    chatID,
		OfferKey:  key,
		Price:     offer.Price.String(),
		OfferJson: string(raw),
	})
}

// ListDuePending returns up to limit outbox items whose retry time has arrived.
func (s *Store) ListDuePending(ctx context.Context, now time.Time, limit int64) ([]PendingItem, error) {
	rows, err := s.q.ListDuePendingNotifications(ctx, ListDuePendingNotificationsParams{
		NextAttemptAt: now.UTC().Format(sqliteTimeLayout),
		Limit:         limit,
	})
	if err != nil {
		return nil, err
	}
	out := make([]PendingItem, 0, len(rows))
	for _, r := range rows {
		var offer models.Offer
		if err := json.Unmarshal([]byte(r.OfferJson), &offer); err != nil {
			_ = s.q.DeletePendingNotification(ctx, DeletePendingNotificationParams{ChatID: r.ChatID, OfferKey: r.OfferKey})
			continue
		}
		out = append(out, PendingItem{
			ChatID:   r.ChatID,
			OfferKey: r.OfferKey,
			Price:    r.Price,
			Offer:    offer,
			Attempts: r.Attempts,
		})
	}
	return out, nil
}

// AckPending marks the offer sent and deletes it from the outbox atomically.
func (s *Store) AckPending(ctx context.Context, chatID int64, key, price string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	qtx := s.q.WithTx(tx)
	if err := qtx.UpsertSentOffer(ctx, UpsertSentOfferParams{
		ChatID:    chatID,
		OfferKey:  key,
		LastPrice: price,
	}); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := qtx.DeletePendingNotification(ctx, DeletePendingNotificationParams{
		ChatID:   chatID,
		OfferKey: key,
	}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// DelayPending increments attempts and schedules the next retry time.
func (s *Store) DelayPending(ctx context.Context, chatID int64, key string, nextAttempt time.Time) error {
	return s.q.BumpPendingNotification(ctx, BumpPendingNotificationParams{
		NextAttemptAt: nextAttempt.UTC().Format(sqliteTimeLayout),
		ChatID:        chatID,
		OfferKey:      key,
	})
}

// GetScanCheckpoint returns the saved watermark for a remote filter scope.
func (s *Store) GetScanCheckpoint(ctx context.Context, scopeKey string) (time.Time, bool, error) {
	raw, err := s.q.GetScanCheckpoint(ctx, scopeKey)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false, err
	}
	return ts, true, nil
}

// SetScanCheckpoint saves the high-water mark for a remote filter scope.
func (s *Store) SetScanCheckpoint(ctx context.Context, scopeKey string, watermark time.Time) error {
	return s.q.UpsertScanCheckpoint(ctx, UpsertScanCheckpointParams{
		ScopeKey:  scopeKey,
		Watermark: watermark.UTC().Format(time.RFC3339Nano),
	})
}

// PruneSentOffers removes rows not seen since cutoff in a bounded batch.
func (s *Store) PruneSentOffers(ctx context.Context, cutoff time.Time, limit int64) (int64, error) {
	return s.q.PruneSentOffers(ctx, PruneSentOffersParams{
		LastSeenAt: cutoff.UTC().Format(sqliteTimeLayout),
		Limit:      limit,
	})
}

func decString(d *decimal.Decimal) sql.NullString {
	if d == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: d.String(), Valid: true}
}

func boolInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func toRules(rows []Rule) []models.Rule {
	out := make([]models.Rule, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRule(r))
	}
	return out
}

func toRule(r Rule) models.Rule {
	return models.Rule{
		ID:       r.ID,
		UserID:   r.UserID,
		ChatID:   r.ChatID,
		Store:    r.Store,
		Query:    r.Query,
		Category: r.Category,
		City:     r.City,
		MinPrice: toDec(r.MinPrice),
		MaxPrice: toDec(r.MaxPrice),
		Enabled:  r.Enabled == 1,
	}
}

func toDec(s sql.NullString) *decimal.Decimal {
	if !s.Valid || s.String == "" {
		return nil
	}
	d, err := decimal.NewFromString(s.String)
	if err != nil {
		return nil
	}
	return &d
}
