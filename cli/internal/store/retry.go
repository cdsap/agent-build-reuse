package store

import (
	"bytes"
	"io"
	"math/rand/v2"
	"net/http"
	"time"
)

const (
	defaultRetryMaxAttempts = 4
	defaultRetryBaseDelay   = 100 * time.Millisecond
	defaultRetryMaxDelay    = 2 * time.Second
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
	// Equal jitter in [d/2, d] to avoid thundering-herd retries across 32 workers.
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// doWithRetry executes an HTTP request created by buildReq with bounded exponential backoff
// on transient network errors and 429/5xx statuses. buildReq is called per attempt so the
// request body can be cleanly replayed.
func doWithRetry(client *http.Client, maxAttempts int, baseDelay time.Duration, buildReq func() (*http.Request, error)) (*http.Response, []byte, error) {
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
		if attempt > 0 {
			time.Sleep(retryDelay(attempt-1, baseDelay, defaultRetryMaxDelay))
		}
		req, err := buildReq()
		if err != nil {
			return nil, nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			lastResp = nil
			lastBody = nil
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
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
