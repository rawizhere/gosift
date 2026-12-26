package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"image/jpeg"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	"github.com/mymmrac/telego/telegoutil"
	"github.com/shopspring/decimal"
	"golang.org/x/image/webp"
	"golang.org/x/sync/errgroup"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/rawizhere/gosift/internal/models"
)

var printer = message.NewPrinter(language.Russian)

const (
	maxMessageLen = 4096
	// maxTitleLen keeps a card under Telegram's 1024-char caption limit.
	maxTitleLen = 600
	// Telegram photo limits and decompression bomb guard.
	maxImagePixels     = 20_000_000
	maxImageDimSum     = 10_000
	maxAspectRatio     = 20
	imageFetchWorkers  = 4
	maxTelegramRetries = 2
	maxRetryAfter      = 30 * time.Second
)

// SendCards sends offers as photo or text messages and returns the offers Telegram accepted.
func (b *Bot) SendCards(ctx context.Context, chatID int64, offers []models.Offer) ([]models.Offer, error) {
	delivered := make([]models.Offer, 0, len(offers))
	var batch []models.Offer

	flushText := func() error {
		if len(batch) == 0 {
			return nil
		}
		chunks := chunkOfferCards(batch)
		batch = nil
		for _, ch := range chunks {
			err := doWithRetryAfter(ctx, sleepWithContext, func() error {
				_, sendErr := b.bot.SendMessage(ctx, &telego.SendMessageParams{
					ChatID:             telego.ChatID{ID: chatID},
					Text:               ch.text,
					ParseMode:          "HTML",
					LinkPreviewOptions: &telego.LinkPreviewOptions{IsDisabled: true},
				})
				return sendErr
			})
			if err != nil {
				return err
			}
			delivered = append(delivered, ch.offers...)
		}
		return nil
	}

	for _, o := range offers {
		if len(o.Images) > 0 {
			if err := flushText(); err != nil {
				return delivered, err
			}
			if err := b.sendOfferWithImages(ctx, chatID, o); err != nil {
				b.log.Warn("send offer with images failed, keep as text",
					"store", o.Store, "key", o.Key, "error", err)
				batch = append(batch, o)
				continue
			}
			delivered = append(delivered, o)
			continue
		}
		batch = append(batch, o)
	}
	if err := flushText(); err != nil {
		return delivered, err
	}
	return delivered, nil
}

type textChunk struct {
	text   string
	offers []models.Offer
}

func chunkOfferCards(offers []models.Offer) []textChunk {
	var chunks []textChunk
	var sb strings.Builder
	var curOffers []models.Offer
	curLen := 0

	for _, o := range offers {
		card := formatCard(o)
		cardLen := utf16Len(card)
		if curLen > 0 && curLen+cardLen > maxMessageLen {
			chunks = append(chunks, textChunk{text: sb.String(), offers: curOffers})
			sb.Reset()
			curOffers = nil
			curLen = 0
		}
		sb.WriteString(card)
		curOffers = append(curOffers, o)
		curLen += cardLen
	}
	if curLen > 0 {
		chunks = append(chunks, textChunk{text: sb.String(), offers: curOffers})
	}
	return chunks
}

// makeTextCards splits formatted HTML cards into messages that each fit within maxMessageLen UTF-16 units.
func makeTextCards(cards []string) []string {
	var chunks []string
	var sb strings.Builder
	curLen := 0

	for _, card := range cards {
		cardLen := utf16Len(card)
		if curLen > 0 && curLen+cardLen > maxMessageLen {
			chunks = append(chunks, sb.String())
			sb.Reset()
			curLen = 0
		}
		sb.WriteString(card)
		curLen += cardLen
	}
	if curLen > 0 {
		chunks = append(chunks, sb.String())
	}
	return chunks
}

// utf16Len returns the number of UTF-16 code units in s, matching Telegram's length limit.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// sendOfferWithImages downloads photos in parallel and sends them in gallery order with the card caption.
func (b *Bot) sendOfferWithImages(ctx context.Context, chatID int64, o models.Offer) error {
	caption := formatCard(o)
	jpegs := b.fetchOfferJPEGs(ctx, o.Store, o.Images)
	if len(jpegs) == 0 {
		return fmt.Errorf("no usable images (%d failed)", len(o.Images))
	}
	if len(jpegs) == 1 {
		return doWithRetryAfter(ctx, sleepWithContext, func() error {
			_, err := b.bot.SendPhoto(ctx, &telego.SendPhotoParams{
				ChatID:    telego.ChatID{ID: chatID},
				Photo:     telegoutil.FileFromBytes(jpegs[0], "photo.jpg"),
				Caption:   caption,
				ParseMode: "HTML",
			})
			return err
		})
	}
	media := make([]telego.InputMedia, 0, len(jpegs))
	for i, jpg := range jpegs {
		photo := &telego.InputMediaPhoto{
			Type:  telego.MediaTypePhoto,
			Media: telegoutil.FileFromBytes(jpg, fmt.Sprintf("photo%d.jpg", i)),
		}
		if i == 0 {
			photo.Caption = caption
			photo.ParseMode = "HTML"
		}
		media = append(media, photo)
	}
	return doWithRetryAfter(ctx, sleepWithContext, func() error {
		_, err := b.bot.SendMediaGroup(ctx, &telego.SendMediaGroupParams{
			ChatID: telego.ChatID{ID: chatID},
			Media:  media,
		})
		return err
	})
}

func (b *Bot) fetchOfferJPEGs(ctx context.Context, store string, urls []string) [][]byte {
	results := make([][]byte, len(urls))
	var hostMu sync.Mutex
	resolvedHost := ""

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(imageFetchWorkers)
	for i, imgURL := range urls {
		idx := i
		rawURL := imgURL
		g.Go(func() error {
			hostMu.Lock()
			pref := resolvedHost
			hostMu.Unlock()

			jpg, usedHost, err := b.fetchImageJPEG(gctx, store, rawURL, pref)
			if err != nil {
				b.log.Debug("image fetch or decode failed", "url", rawURL, "error", err)
				return nil
			}
			if usedHost != "" {
				hostMu.Lock()
				resolvedHost = usedHost
				hostMu.Unlock()
			}
			results[idx] = jpg
			return nil
		})
	}
	_ = g.Wait()

	jpegs := make([][]byte, 0, len(urls))
	for _, jpg := range results {
		if jpg != nil {
			jpegs = append(jpegs, jpg)
		}
	}
	return jpegs
}

// fetchImageJPEG downloads and converts an image, rewriting CDN hosts only for komissionki.
func (b *Bot) fetchImageJPEG(ctx context.Context, store, imgURL, preferredHost string) ([]byte, string, error) {
	if store != "komissionki" || len(b.cdnHosts) == 0 {
		data, err := b.hc.GetBytes(ctx, imgURL)
		if err != nil {
			return nil, "", err
		}
		jpg, err := toJPEG(data)
		return jpg, "", err
	}
	hosts := b.candidateHosts(preferredHost)
	var lastErr error
	for _, host := range hosts {
		data, err := b.hc.GetBytes(ctx, withHost(imgURL, host))
		if err != nil {
			lastErr = err
			continue
		}
		jpg, err := toJPEG(data)
		if err != nil {
			lastErr = err
			continue
		}
		return jpg, host, nil
	}
	return nil, "", lastErr
}

func (b *Bot) candidateHosts(preferred string) []string {
	if preferred == "" {
		return b.cdnHosts
	}
	out := make([]string, 0, len(b.cdnHosts)+1)
	out = append(out, preferred)
	for _, h := range b.cdnHosts {
		if h != preferred {
			out = append(out, h)
		}
	}
	return out
}

// withHost swaps the host of an absolute URL.
func withHost(raw, host string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	u.Host = host
	return u.String()
}

// toJPEG passes through JPEG bytes or converts validated WebP to JPEG for Telegram uploads.
func toJPEG(data []byte) ([]byte, error) {
	if isJPEG(data) {
		return data, nil
	}
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if err := validateImageDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, err := webp.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func isJPEG(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF
}

func validateImageDimensions(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}
	if int64(w)*int64(h) > maxImagePixels {
		return fmt.Errorf("image too large: %dx%d", w, h)
	}
	if w+h > maxImageDimSum {
		return fmt.Errorf("image dimensions exceed Telegram limit: %dx%d", w, h)
	}
	if w > h*maxAspectRatio || h > w*maxAspectRatio {
		return fmt.Errorf("image aspect ratio exceeds Telegram limit: %dx%d", w, h)
	}
	return nil
}

func retryAfterDuration(err error) (time.Duration, bool) {
	var apiErr *telegoapi.Error
	if !errors.As(err, &apiErr) || apiErr.ErrorCode != http.StatusTooManyRequests {
		return 0, false
	}
	secs := 1
	if apiErr.Parameters != nil && apiErr.Parameters.RetryAfter > 0 {
		secs = apiErr.Parameters.RetryAfter
	}
	wait := time.Duration(secs) * time.Second
	if wait > maxRetryAfter {
		wait = maxRetryAfter
	}
	return wait, true
}

func doWithRetryAfter(ctx context.Context, sleepFn func(context.Context, time.Duration) error, fn func() error) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		wait, ok := retryAfterDuration(err)
		if !ok || attempt >= maxTelegramRetries {
			return err
		}
		if sleepErr := sleepFn(ctx, wait); sleepErr != nil {
			return sleepErr
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (b *Bot) SendAlert(ctx context.Context, chatID int64, store string, err error) error {
	text := fmt.Sprintf("Магазин %s временно недоступен: %s", store, err.Error())
	return doWithRetryAfter(ctx, sleepWithContext, func() error {
		_, sendErr := b.bot.SendMessage(ctx, &telego.SendMessageParams{
			ChatID: telego.ChatID{ID: chatID},
			Text:   text,
		})
		return sendErr
	})
}

func formatCard(o models.Offer) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>Магазин:</b> %s\n", html.EscapeString(o.Store))
	if o.Category != "" {
		fmt.Fprintf(&sb, "<b>Категория:</b> %s\n", html.EscapeString(o.Category))
	}
	fmt.Fprintf(&sb, "<b>Товар:</b> %s\n", html.EscapeString(truncate(o.Title, maxTitleLen)))
	price := formatPrice(o.Price)
	if o.OldPrice != nil {
		price += fmt.Sprintf(" (было %s)", formatPrice(*o.OldPrice))
	}
	fmt.Fprintf(&sb, "<b>Цена:</b> %s\n", price)
	if isHTTPURL(o.URL) {
		fmt.Fprintf(&sb, "<a href=\"%s\">Ссылка</a>\n", html.EscapeString(o.URL))
	}
	sb.WriteString("\n")
	return sb.String()
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func formatPrice(v decimal.Decimal) string {
	if v.IsInteger() {
		return printer.Sprintf("%d ₽", v.IntPart())
	}
	return printer.Sprintf("%s ₽", v.StringFixed(2))
}

func truncate(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}
