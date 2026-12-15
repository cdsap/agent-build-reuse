package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"time"
)

const (
	defaultRetryMaxAttempts = 4
	defaultRetryBaseDelay   = 100 * time.Millisecond
	defaultRetryMaxDelay    = 2 * time.Second
	defaultMaxResponseBytes = 512 * 1024 * 1024 // 512 MiB cap on buffered HTTP responses
)

func isRetryableHTTPStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func retryDelay(attempt int, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		base = defaultRetryBaseDelay
	}
	if maxDelay <= 0 {
		maxDelay = defaultRetryMaxDelay
	}
	d := base << attempt
	if d > maxDelay {
		d = maxDelay
	}
	// Equal jitter in [d/2, d] to avoid thundering-herd retries across concurrent workers.
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = defaultMaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeds limit of %d bytes", limit)
	}
	return data, nil
}

// doWithRetry executes an HTTP request created by buildReq with bounded exponential backoff
// on transient network errors and 429/5xx statuses.
func doWithRetry(client *http.Client, maxAttempts int, baseDelay time.Duration, buildReq func() (*http.Request, error)) (*http.Response, []byte, error) {
	return doWithRetryContext(context.Background(), client, maxAttempts, baseDelay, defaultMaxResponseBytes, func(_ context.Context) (*http.Request, error) {
		return buildReq()
	})
}

// doWithRetryContext executes an HTTP request created by buildReq with context-cancellable
// exponential backoff and bounded response buffering.
func doWithRetryContext(
	ctx context.Context,
	client *http.Client,
	maxAttempts int,
	baseDelay time.Duration,
	maxRespBytes int64,
	buildReq func(context.Context) (*http.Request, error),
) (*http.Response, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxAttempts <= 0 {
		maxAttempts = defaultRetryMaxAttempts
	}
	if baseDelay <= 0 {
		baseDelay = defaultRetryBaseDelay
	}

	var (
		lastResp *http.Response
		lastBody []byte
		lastErr  error
	)
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if attempt > 0 {
			timer := time.NewTimer(retryDelay(attempt-1, baseDelay, defaultRetryMaxDelay))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, nil, ctx.Err()
			case <-timer.C:
			}
		}
		req, err := buildReq(ctx)
		if err != nil {
			return nil, nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			lastErr = err
			lastResp = nil
			lastBody = nil
			continue
		}
		body, readErr := readBounded(resp.Body, maxRespBytes)
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			lastResp = nil
			lastBody = nil
			continue
		}
		if isRetryableHTTPStatus(resp.StatusCode) && attempt+1 < maxAttempts {
			lastResp = resp
			lastBody = body
			lastErr = nil
			continue
		}
		return resp, body, nil
	}
	return lastResp, lastBody, lastErr
}

// bytesReaderOrNil returns a fresh io.Reader over payload (or nil when payload is nil).
func bytesReaderOrNil(payload []byte) io.Reader {
	if payload == nil {
		return nil
	}
	return bytes.NewReader(payload)
}
