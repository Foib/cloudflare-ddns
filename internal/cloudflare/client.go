// Package cloudflare is a small client for the parts of the Cloudflare API that
// are needed to keep DNS records up to date. It has no way to delete anything.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/Foib/cloudflare-ddns/internal/config"
)

const (
	defaultBaseURL = "https://api.cloudflare.com/client/v4"

	attemptTimeout = 30 * time.Second
	maxAttempts    = 3
	firstBackoff   = time.Second
	maxResponse    = 4 << 20

	// Cloudflare blocks for five minutes when the rate limit is exceeded.
	defaultPause = 5 * time.Minute
	maxPause     = time.Hour
)

// Client calls the Cloudflare API. It is safe for concurrent use.
type Client struct {
	baseURL string
	token   config.Token
	http    *http.Client

	// Replaced in tests.
	timeout time.Duration
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error

	mu          sync.Mutex
	zones       map[string]string // zone name -> ID
	pausedUntil time.Time
}

// New returns a client that authenticates with token.
func New(token config.Token) *Client {
	return &Client{
		baseURL: defaultBaseURL,
		token:   token,
		http: &http.Client{
			// The API doesn't redirect, and the token must not go elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		timeout: attemptTimeout,
		now:     time.Now,
		sleep:   sleep,
		zones:   map[string]string{},
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil

	case <-ctx.Done():
		return ctx.Err()
	}
}

// envelope wraps every API response.
type envelope struct {
	Success    bool            `json:"success"`
	Errors     []Detail        `json:"errors"`
	Result     json.RawMessage `json:"result"`
	ResultInfo struct {
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// call makes a request and decodes the result into out. It retries failures that
// may be temporary, except for POST: repeating one that did reach Cloudflare
// would create a second record.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, body, out any) (*envelope, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}

	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	for attempt := 1; ; attempt++ {
		env, err := c.attempt(ctx, method, target, payload)
		if err == nil {
			if out != nil {
				if err := json.Unmarshal(env.Result, out); err != nil {
					return nil, fmt.Errorf("unexpected response from Cloudflare: %w", err)
				}
			}

			return env, nil
		}

		if !temporary(err) || ctx.Err() != nil {
			return nil, err
		}

		if method == http.MethodPost {
			return nil, fmt.Errorf("%w (it may have taken effect anyway)", err)
		}

		if attempt == maxAttempts {
			return nil, fmt.Errorf("%w (tried %d times)", err, attempt)
		}

		// Between half and all of 1s, 2s, ...
		backoff := firstBackoff << (attempt - 1)
		backoff = backoff/2 + rand.N(backoff/2)
		if sleepErr := c.sleep(ctx, backoff); sleepErr != nil {
			return nil, errors.Join(err, sleepErr)
		}
	}
}

func (c *Client) attempt(ctx context.Context, method, target string, payload []byte) (*envelope, error) {
	if err := c.checkPaused(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	// When the public address changes, open connections go dead without notice.
	// Reusing one would make requests time out just when an update is needed.
	req.Close = true

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &networkError{err}
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, &networkError{err}
	}

	if len(data) > maxResponse {
		return nil, errors.New("response from Cloudflare is too long")
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, c.pause(resp.Header.Get("Retry-After"))
	}

	var env envelope
	jsonErr := json.Unmarshal(data, &env)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || (jsonErr == nil && !env.Success) {
		// Failures outside the API itself may not be JSON; the status is enough.
		return nil, &Error{Status: resp.StatusCode, Details: env.Errors}
	}

	if jsonErr != nil {
		return nil, fmt.Errorf("unexpected response from Cloudflare: %w", jsonErr)
	}

	return &env, nil
}

// pause blocks further requests until the rate limit has passed.
func (c *Client) pause(retryAfter string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	wait := defaultPause
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds >= 0 {
		// Compare in seconds: a huge value would overflow a Duration.
		wait = time.Duration(min(seconds, int(maxPause/time.Second))) * time.Second
	}

	if until := c.now().Add(wait); until.After(c.pausedUntil) {
		c.pausedUntil = until
	}

	return &RateLimitError{c.pausedUntil}
}

func (c *Client) checkPaused() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.now().Before(c.pausedUntil) {
		return &RateLimitError{c.pausedUntil}
	}

	return nil
}
