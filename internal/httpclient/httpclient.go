// Package httpclient provides a store-parser HTTP client with browser TLS fingerprint impersonation, rate limiting and retries.
package httpclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	nethttp "net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	"golang.org/x/time/rate"

	"github.com/rawizhere/gosift/internal/config"
)

// maxImageBytes caps a single downloaded image.
const maxImageBytes = 10 << 20

// fingerprint pairs a browser TLS/HTTP2 profile with a matching User-Agent; a mismatch would be a bot signal.
type fingerprint struct {
	name      string
	profile   profiles.ClientProfile
	userAgent string
}

// fingerprintPool holds desktop and mobile browser fingerprints.
var fingerprintPool = []fingerprint{
	{
		name:      "chrome_152_win",
		profile:   profiles.Chrome_152,
		userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36",
	},
	{
		name:      "chrome_150_win",
		profile:   profiles.Chrome_150,
		userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36",
	},
	{
		name:      "firefox_148_mac",
		profile:   profiles.Firefox_148,
		userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:148.0) Gecko/20100101 Firefox/148.0",
	},
	{
		name:      "safari_ios_18_5",
		profile:   profiles.Safari_IOS_18_5,
		userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1",
	},
	{
		name:      "safari_16_mac",
		profile:   profiles.Safari_16_0,
		userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.0 Safari/605.1.15",
	},
}

// pickFingerprint returns a random fingerprint from the pool.
func pickFingerprint() fingerprint {
	return fingerprintPool[rand.IntN(len(fingerprintPool))]
}

type Client struct {
	mu        sync.Mutex
	tc        tls_client.HttpClient
	fp        fingerprint
	rotatedAt time.Time
	cfg       *config.Config
	log       *slog.Logger
	limit     map[string]*rate.Limiter
}

// New creates a client with a random browser fingerprint, optional proxy and per-store rate limiting.
func New(cfg *config.Config, log *slog.Logger) (*Client, error) {
	fp := pickFingerprint()
	tc, err := newTLS(cfg, fp)
	if err != nil {
		return nil, fmt.Errorf("tls client: %w", err)
	}
	c := &Client{tc: tc, fp: fp, cfg: cfg, log: log, rotatedAt: time.Now(), limit: map[string]*rate.Limiter{}}
	return c, nil
}

// newTLS builds an impersonation client for the fingerprint with a fresh cookie jar.
func newTLS(cfg *config.Config, fp fingerprint) (tls_client.HttpClient, error) {
	opts := []tls_client.HttpClientOption{
		tls_client.WithClientProfile(fp.profile),
		tls_client.WithCookieJar(tls_client.NewCookieJar()),
		tls_client.WithTimeoutSeconds(int(cfg.ParseTimeout.Seconds()) + 1),
	}
	if cfg.HTTPProxy != "" {
		opts = append(opts, tls_client.WithProxyUrl(cfg.HTTPProxy))
	}
	return tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)
}

func (c *Client) limiter(store string) *rate.Limiter {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.limit[store]
	if !ok {
		l = rate.NewLimiter(rate.Limit(c.cfg.StoreRPS), 1)
		c.limit[store] = l
	}
	return l
}

// maybeRotate switches to a fresh fingerprint once the current one outlives the parse interval.
func (c *Client) maybeRotate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.rotatedAt) < c.cfg.ParseInterval {
		return
	}
	fp := pickFingerprint()
	for fp.name == c.fp.name {
		fp = pickFingerprint()
	}
	tc, err := newTLS(c.cfg, fp)
	if err != nil {
		return // keep the current fingerprint on rebuild failure
	}
	c.tc.CloseIdleConnections()
	c.tc = tc
	c.fp = fp
	c.rotatedAt = time.Now()
	c.log.Info("fingerprint rotated", "profile", fp.name)
}

// shouldRetry reports whether a status is worth retrying: 429, 5xx except 501 and, for API calls, 404.
// A 404 can come from a broken load-balancer node, so the retry must dial a fresh connection.
func shouldRetry(status int, retryNotFound bool) bool {
	if retryNotFound && status == nethttp.StatusNotFound {
		return true
	}
	return status == nethttp.StatusTooManyRequests || (status >= 500 && status != nethttp.StatusNotImplemented)
}

// backoff returns the wait before the given retry attempt.
func (c *Client) backoff(attempt int) time.Duration {
	floor := c.cfg.ParseRetryBackoff
	ceil := 5 * floor
	wait := floor << attempt
	if wait > ceil || wait <= 0 {
		wait = ceil
	}
	return wait + rand.N(wait)
}

// Do sends the request with per-store rate limiting and retries on transport errors, 404, 429 and 5xx except 501.
func (c *Client) Do(ctx context.Context, req *nethttp.Request, store string) (*nethttp.Response, error) {
	c.maybeRotate()
	return c.doWithRetries(ctx, req, c.limiter(store))
}

const maxRetryAfter = time.Minute

func retryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(maxRetryAfter/time.Second))) * time.Second
	}
	if deadline, err := nethttp.ParseTime(value); err == nil {
		return min(maxRetryAfter, max(0, time.Until(deadline)))
	}
	return 0
}

// doWithRetries sends the request up to ParseRetries+1 times, recycling connections between attempts.
func (c *Client) doWithRetries(ctx context.Context, req *nethttp.Request, limiter *rate.Limiter) (*nethttp.Response, error) {
	retries := c.cfg.ParseRetries
	var resp *nethttp.Response
	var err error
	for attempt := 0; ; attempt++ {
		if limiter != nil {
			if err := limiter.Wait(ctx); err != nil {
				return nil, err
			}
		}
		resp, err = c.send(req.WithContext(ctx))
		if err == nil && !shouldRetry(resp.StatusCode, limiter != nil) {
			return resp, nil
		}
		if attempt >= retries {
			if err != nil {
				return nil, err
			}
			return resp, nil
		}
		wait := c.backoff(attempt)
		if resp != nil {
			if resp.StatusCode == nethttp.StatusTooManyRequests {
				wait = max(wait, retryAfter(resp.Header.Get("Retry-After")))
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			c.log.Warn("request retry", "attempt", attempt+1, "status", resp.StatusCode)
		} else {
			c.log.Warn("request retry", "attempt", attempt+1, "error", err)
		}
		if limiter != nil && resp != nil && resp.StatusCode == nethttp.StatusNotFound {
			c.mu.Lock()
			c.tc.CloseIdleConnections()
			c.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// send converts the request to fhttp for tls-client and converts the response back.
func (c *Client) send(req *nethttp.Request) (*nethttp.Response, error) {
	c.mu.Lock()
	tc, ua := c.tc, c.fp.userAgent
	c.mu.Unlock()
	freq, err := toFHTTP(req, ua)
	if err != nil {
		return nil, err
	}
	fresp, err := tc.Do(freq)
	if err != nil {
		return nil, err
	}
	return fromFHTTP(fresp, req), nil
}

// toFHTTP builds an fhttp request from a net/http request with a buffered body.
func toFHTTP(req *nethttp.Request, ua string) (*fhttp.Request, error) {
	var body io.Reader
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read request body: %w", err)
		}
		_ = req.Body.Close()
		body = bytes.NewReader(data)
	}
	freq, err := fhttp.NewRequest(req.Method, req.URL.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	freq = freq.WithContext(req.Context())
	for key, vals := range req.Header {
		for _, v := range vals {
			freq.Header.Add(key, v)
		}
	}
	if ua != "" && req.Header.Get("User-Agent") == "" {
		freq.Header.Set("User-Agent", ua)
	}
	// Send user-agent first so the header order matches real browsers.
	order := []string{"user-agent"}
	for _, key := range slices.Sorted(maps.Keys(freq.Header)) {
		lower := strings.ToLower(key)
		if lower != "user-agent" && lower != fhttp.HeaderOrderKey && lower != fhttp.PHeaderOrderKey {
			order = append(order, lower)
		}
	}
	freq.Header[fhttp.HeaderOrderKey] = order
	if req.Host != "" {
		freq.Host = req.Host
	}
	return freq, nil
}

// fromFHTTP converts a tls-client response back to net/http.
func fromFHTTP(fresp *fhttp.Response, req *nethttp.Request) *nethttp.Response {
	resp := &nethttp.Response{
		Status:        fresp.Status,
		StatusCode:    fresp.StatusCode,
		Proto:         fresp.Proto,
		ProtoMajor:    fresp.ProtoMajor,
		ProtoMinor:    fresp.ProtoMinor,
		Header:        nethttp.Header{},
		ContentLength: fresp.ContentLength,
		Body:          fresp.Body,
		Request:       req,
	}
	if resp.Body == nil {
		resp.Body = nethttp.NoBody
	}
	for key, vals := range fresp.Header {
		if key == fhttp.HeaderOrderKey || key == fhttp.PHeaderOrderKey {
			continue
		}
		for _, v := range vals {
			resp.Header.Add(key, v)
		}
	}
	return resp
}

// GetBytes downloads a small payload without the per-store rate limiter; 404 is not retried.
func (c *Client) GetBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.doWithRetries(ctx, req, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != nethttp.StatusOK {
		return nil, fmt.Errorf("get %s: status %d", rawURL, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", rawURL, err)
	}
	if len(data) > maxImageBytes {
		return nil, fmt.Errorf("get %s: payload too large", rawURL)
	}
	return data, nil
}
