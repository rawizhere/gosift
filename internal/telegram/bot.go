package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mymmrac/telego"

	"github.com/rawizhere/gosift/internal/config"
	"github.com/rawizhere/gosift/internal/httpclient"
	"github.com/rawizhere/gosift/internal/parser"
	"github.com/rawizhere/gosift/internal/repo"
)

const telegramHTTPTimeout = 60 * time.Second

type Bot struct {
	bot      *telego.Bot
	repo     *repo.Store
	parser   parser.Registry
	cfg      *config.Config
	log      *slog.Logger
	hc       *httpclient.Client
	cdnHosts []string
	allowed  map[int64]bool
	stores   []string
}

func New(cfg *config.Config, store *repo.Store, parsers parser.Registry, log *slog.Logger, hc *httpclient.Client) (*Bot, error) {
	httpClient, err := telegramHTTPClient(cfg.HTTPProxy)
	if err != nil {
		return nil, fmt.Errorf("telegram http client: %w", err)
	}
	bot, err := telego.NewBot(cfg.TelegramBotToken,
		telego.WithHTTPClient(httpClient),
		telego.WithLogger(slogAdapter{log: log, token: cfg.TelegramBotToken}),
	)
	if err != nil {
		return nil, fmt.Errorf("create bot: %w", err)
	}
	return &Bot{
		bot:      bot,
		repo:     store,
		parser:   parsers,
		cfg:      cfg,
		log:      log,
		hc:       hc,
		cdnHosts: cdnHosts(cfg),
		allowed:  cfg.AllowedUserIDs,
		stores:   parsers.Names(),
	}, nil
}

func telegramHTTPClient(proxyRaw string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyRaw != "" {
		proxyURL, err := url.Parse(proxyRaw)
		if err != nil {
			return nil, fmt.Errorf("parse proxy url: %w", err)
		}
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{
		Transport: tr,
		Timeout:   telegramHTTPTimeout,
	}, nil
}

func (b *Bot) Run(ctx context.Context) error {
	updates, err := b.bot.UpdatesViaLongPolling(ctx, nil)
	if err != nil {
		return fmt.Errorf("long polling: %w", err)
	}
	for update := range updates {
		b.handle(ctx, update)
	}
	if ctx.Err() == nil {
		return fmt.Errorf("telegram long polling stopped unexpectedly")
	}
	return nil
}

func (b *Bot) handle(ctx context.Context, update telego.Update) {
	if update.Message != nil && update.Message.From != nil && update.Message.Text != "" {
		b.handleMessage(ctx, update.Message)
		return
	}
	if update.CallbackQuery != nil && update.CallbackQuery.Message != nil {
		b.handleCallback(ctx, update.CallbackQuery)
	}
}

func (b *Bot) allowedUser(userID int64) bool {
	if len(b.allowed) == 0 {
		return true
	}
	return b.allowed[userID]
}

// cdnHosts returns the image CDN hosts, primary first.
func cdnHosts(cfg *config.Config) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			return
		}
		if !seen[u.Host] {
			seen[u.Host] = true
			out = append(out, u.Host)
		}
	}
	add(cfg.StoreCDNURL)
	for _, raw := range strings.Split(cfg.StoreCDNFallbacks, ",") {
		add(raw)
	}
	return out
}
