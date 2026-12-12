package datasource

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// RateLimiter enforces a minimum interval between outgoing HTTP requests (thread-safe).
type RateLimiter struct {
	mu        sync.Mutex
	minDelay  time.Duration
	lastReqAt time.Time
}

// NewRateLimiter constructs a pacing limiter with the given minimum delay between requests.
func NewRateLimiter(minDelay time.Duration) *RateLimiter {
	return &RateLimiter{minDelay: minDelay}
}

// SetMinDelay updates the minimum delay (useful in tests to disable pacing).
func (l *RateLimiter) SetMinDelay(d time.Duration) {
	l.mu.Lock()
	l.minDelay = d
	l.mu.Unlock()
}

// Wait blocks until the next request slot is available or ctx is cancelled.
func (l *RateLimiter) Wait(ctx context.Context) error {
	l.mu.Lock()
	delay := l.minDelay
	if delay <= 0 {
		l.mu.Unlock()
		return nil
	}
	now := time.Now()
	wait := l.lastReqAt.Add(delay).Sub(now)
	if wait > 0 {
		l.lastReqAt = now.Add(wait)
	} else {
		l.lastReqAt = now
	}
	l.mu.Unlock()

	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// DoWithRetry executes an HTTP request with optional rate limiting and exponential backoff retry
// on transient transport errors, HTTP 429 (Too Many Requests), and HTTP 5xx server errors.
func DoWithRetry(ctx context.Context, client *http.Client, limiter *RateLimiter, req *http.Request, maxAttempts int) (*http.Response, error) {
	if maxAttempts <= 0 {
		maxAttempts = 3
	}

	var lastErr error
	backoff := 250 * time.Millisecond

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if limiter != nil {
			if err := limiter.Wait(ctx); err != nil {
				return nil, err
			}
		}

		// Clone request for safe retry
		attemptReq := req.Clone(ctx)
		if req.Body != nil && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			attemptReq.Body = body
		}

		resp, err := client.Do(attemptReq)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil || attempt == maxAttempts {
				return nil, lastErr
			}
			if !sleepCtx(ctx, backoff) {
				return nil, ctx.Err()
			}
			backoff *= 2
			continue
		}

		// Retry on 429 or 5xx
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < maxAttempts {
			wait := backoff
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, parseErr := strconv.Atoi(ra); parseErr == nil && secs > 0 && secs <= 15 {
					wait = time.Duration(secs) * time.Second
				}
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()

			if !sleepCtx(ctx, wait) {
				return nil, ctx.Err()
			}
			backoff *= 2
			continue
		}

		return resp, nil
	}
	return nil, lastErr
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
