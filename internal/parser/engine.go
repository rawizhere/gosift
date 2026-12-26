package parser

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/rawizhere/gosift/internal/config"
	"github.com/rawizhere/gosift/internal/models"
	"github.com/rawizhere/gosift/internal/repo"
)

const consecutiveFailures = 3

type Sender interface {
	SendCards(ctx context.Context, chatID int64, offers []models.Offer) ([]models.Offer, error)
	SendAlert(ctx context.Context, chatID int64, store string, err error) error
}

type Engine struct {
	repo      *repo.Store
	registry  Registry
	sender    Sender
	cfg       *config.Config
	log       *slog.Logger
	lastAlert map[int64]time.Time
	fails     map[int64]int
}

func NewEngine(store *repo.Store, registry Registry, sender Sender, cfg *config.Config, log *slog.Logger) *Engine {
	return &Engine{
		repo:      store,
		registry:  registry,
		sender:    sender,
		cfg:       cfg,
		log:       log,
		lastAlert: map[int64]time.Time{},
		fails:     map[int64]int{},
	}
}

// Run parses every ParseInterval after a random start delay, until ctx is done.
func (e *Engine) Run(ctx context.Context) error {
	e.jitterSleep(ctx)
	ticker := time.NewTicker(e.cfg.ParseInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := e.RunOnce(ctx); err != nil && ctx.Err() == nil {
			e.log.Error("parse cycle failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

type scanKey struct{ store, category, minPrice, maxPrice string }

type scanGroup struct {
	scope string
	rules []models.Rule
}

func groupRules(rules []models.Rule) []scanGroup {
	var groups []scanGroup
	indices := make(map[scanKey]int)
	for _, r := range rules {
		k := scanKey{store: r.Store, category: r.Category}
		if ref, ok := models.ParseCategoryRef(r.Category); ok {
			ref.Title = ""
			k.category = ref.Encode()
		}
		if r.MinPrice != nil {
			k.minPrice = r.MinPrice.String()
		}
		if r.MaxPrice != nil {
			k.maxPrice = r.MaxPrice.String()
		}
		i, ok := indices[k]
		if !ok {
			i = len(groups)
			indices[k] = i
			groups = append(groups, scanGroup{scope: fmt.Sprintf("%q/%q/%q/%q", k.store, k.category, k.minPrice, k.maxPrice)})
		}
		groups[i].rules = append(groups[i].rules, r)
	}
	return groups
}

func (e *Engine) RunOnce(ctx context.Context) error {
	scanErr := e.scan(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	sent, flushErr := e.flushPending(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := e.repo.PruneSentOffers(ctx, time.Now().Add(-30*24*time.Hour), 500); err != nil {
		e.log.Warn("prune sent offers", "error", err)
	}
	e.log.Info("parse cycle done", "sent", sent)
	return errors.Join(scanErr, flushErr)
}

type notificationKey struct {
	chatID int64
	key    string
}

func (e *Engine) scan(ctx context.Context) error {
	rules, err := e.repo.ListEnabledRules(ctx)
	if err != nil {
		return fmt.Errorf("list rules: %w", err)
	}
	seen := make(map[notificationKey]bool)
	var scanErr error
	for i, group := range groupRules(rules) {
		if err := ctx.Err(); err != nil {
			return err
		}
		rule := group.rules[0]
		if e.registry[rule.Store] == nil || (rule.Store == "komissionki" && !e.cfg.StoreEnabled) {
			e.log.Debug("skip inactive store", "store", rule.Store)
			continue
		}
		if i > 0 {
			e.jitterSleep(ctx)
		}
		if err := e.scanGroup(ctx, group, seen); err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			scanErr = errors.Join(scanErr, err)
		}
	}
	return scanErr
}

func (e *Engine) scanGroup(ctx context.Context, group scanGroup, seen map[notificationKey]bool) error {
	watermark, ok, err := e.repo.GetScanCheckpoint(ctx, group.scope)
	if err != nil {
		return fmt.Errorf("load checkpoint: %w", err)
	}
	start := time.Now()
	since := start.Add(-2 * e.cfg.ParseInterval)
	if ok {
		since = watermark.Add(-2 * time.Minute)
	}
	offers, err := e.search(ctx, group.rules[0], since)
	if errors.Is(err, context.Canceled) {
		return err
	}
	if err != nil {
		for _, r := range group.rules {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			e.alert(ctx, r, err)
		}
		return nil
	}
	for _, r := range group.rules {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delete(e.fails, r.ID)
		matches := compileMatcher(r)
		for _, o := range offers {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !matches(o) {
				continue
			}
			id := notificationKey{r.ChatID, offerKey(o)}
			if seen[id] {
				continue
			}
			if err := e.enqueue(ctx, id, o); err != nil {
				return fmt.Errorf("queue offer for rule %d: %w", r.ID, err)
			}
			seen[id] = true
		}
	}
	// Advance only after every match is recorded, so a failed write can be replayed.
	return e.repo.SetScanCheckpoint(ctx, group.scope, start)
}

func (e *Engine) enqueue(ctx context.Context, id notificationKey, o models.Offer) error {
	notify, prev, err := e.repo.CheckOffer(ctx, id.chatID, id.key, o.Price.String())
	if err != nil || !notify {
		return err
	}
	if o.OldPrice == nil {
		o.OldPrice = prev
	}
	return e.repo.EnqueuePending(ctx, id.chatID, id.key, o)
}

func pendingBackoff(attempts int64) time.Duration {
	return min(5*time.Minute<<min(attempts, 7), 6*time.Hour)
}

func (e *Engine) flushPending(ctx context.Context) (int, error) {
	items, err := e.repo.ListDuePending(ctx, time.Now(), 200)
	if err != nil {
		return 0, fmt.Errorf("list pending: %w", err)
	}
	sent := 0
	var flushErr error
	// ListDuePending orders rows by chat.
	for len(items) > 0 {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		chatID := items[0].ChatID
		var offers []models.Offer
		for _, item := range items {
			if item.ChatID != chatID {
				break
			}
			offers = append(offers, item.Offer)
		}
		batch := items[:len(offers)]
		items = items[len(offers):]
		sortOffers(offers)
		delivered, err := e.sender.SendCards(ctx, chatID, offers)
		if err != nil {
			e.log.Error("send cards", "chat", chatID, "error", err)
		}
		accepted := make(map[string]bool, len(delivered))
		for _, o := range delivered {
			accepted[offerKey(o)] = true
		}
		now := time.Now()
		for _, item := range batch {
			if ctx.Err() != nil {
				return sent, ctx.Err()
			}
			if accepted[item.OfferKey] {
				sent++
				err = e.repo.AckPending(ctx, chatID, item.OfferKey, item.Price)
			} else {
				err = e.repo.DelayPending(ctx, chatID, item.OfferKey, now.Add(pendingBackoff(item.Attempts)))
			}
			if err != nil {
				flushErr = errors.Join(flushErr, fmt.Errorf("update pending for chat %d: %w", chatID, err))
			}
		}
	}
	return sent, flushErr
}

func (e *Engine) search(ctx context.Context, rule models.Rule, since time.Time) (offers []models.Offer, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in parse rule: %v", r)
		}
	}()
	p, err := e.registry.Get(rule.Store)
	if err != nil {
		return nil, err
	}
	return p.Search(ctx, rule, SearchOptions{Since: since})
}

// splitQuery returns the lowercased required words and the words excluded with a leading '-'.
func splitQuery(q string) (pos, neg []string) {
	for _, t := range strings.Fields(strings.ToLower(q)) {
		if w, ok := strings.CutPrefix(t, "-"); ok {
			if w != "" {
				neg = append(neg, w)
			}
			continue
		}
		pos = append(pos, t)
	}
	return pos, neg
}

func compileMatcher(rule models.Rule) func(models.Offer) bool {
	pos, neg := splitQuery(rule.Query)
	city := strings.TrimSpace(rule.City)
	return func(offer models.Offer) bool {
		if !priceInRange(rule.MinPrice, rule.MaxPrice, offer.Price) {
			return false
		}
		if city != "" && !strings.EqualFold(city, strings.TrimSpace(offer.City)) {
			return false
		}
		if len(pos)+len(neg) == 0 {
			return true
		}
		// Every query word must appear in the title or description, in any order.
		text := strings.ToLower(offer.Title + " " + offer.Description)
		for _, w := range pos {
			if !strings.Contains(text, w) {
				return false
			}
		}
		for _, w := range neg {
			if strings.Contains(text, w) {
				return false
			}
		}
		return true
	}
}

func priceInRange(min, max *decimal.Decimal, price decimal.Decimal) bool {
	if min != nil && price.LessThan(*min) {
		return false
	}
	if max != nil && price.GreaterThan(*max) {
		return false
	}
	return true
}

func sortOffers(offers []models.Offer) {
	sort.SliceStable(offers, func(i, j int) bool {
		return offers[i].Price.LessThan(offers[j].Price)
	})
}

func offerKey(o models.Offer) string {
	if o.Key != "" {
		return o.Store + "|" + o.Key
	}
	return o.Store + "|" + o.URL + "|" + o.Title
}

func (e *Engine) jitterSleep(ctx context.Context) {
	if e.cfg.ParseJitter <= 0 {
		return
	}
	timer := time.NewTimer(rand.N(e.cfg.ParseJitter))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func (e *Engine) alert(ctx context.Context, rule models.Rule, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	e.log.Error("parse rule failed", "rule", rule.ID, "store", rule.Store, "error", err)
	key := rule.ID
	e.fails[key]++
	if e.fails[key] < consecutiveFailures || time.Since(e.lastAlert[key]) < e.cfg.NotifyAlertInterval {
		return
	}
	alertCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := e.sender.SendAlert(alertCtx, rule.ChatID, rule.Store, errors.New("не удалось получить объявления")); err != nil {
		e.log.Error("send alert", "chat", rule.ChatID, "error", err)
		return
	}
	e.lastAlert[key] = time.Now()
	delete(e.fails, key)
}
