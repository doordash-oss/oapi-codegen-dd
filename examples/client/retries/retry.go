package retries

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// retryTransport retries requests that failed in a way that is safe to repeat.
// It is a starting point to copy and adjust, not a library: the choices in
// shouldRetry and delay are exactly the ones that differ between services.
type retryTransport struct {
	next       http.RoundTripper
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
}

// RoundTrip sends req, and sends it again while the policy allows.
func (t retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()

	// A body can only be sent again when it can be recreated. The generated
	// client sets GetBody for every request it builds, but a request editor
	// that swaps the body may not.
	maxRetries := t.maxRetries
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		maxRetries = 0
	}

	for attempt := 0; ; attempt++ {
		resp, err := t.next.RoundTrip(req)
		if attempt >= maxRetries || !shouldRetry(req, resp, err) {
			return resp, err
		}

		wait, ok := t.delay(ctx, attempt, resp)
		if !ok {
			return resp, err
		}

		// The connection is reused only when the body is read to the end and
		// closed. Cap the read: a huge error page is not worth waiting for.
		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}

		next := req.Clone(ctx)
		if req.GetBody != nil {
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, bodyErr
			}
			next.Body = body
		}
		req = next

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// shouldRetry reports whether the outcome of an attempt is worth another one.
func shouldRetry(req *http.Request, resp *http.Response, err error) bool {
	if req.Context().Err() != nil || !repeatable(req) {
		return false
	}
	if err != nil {
		return true
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// repeatable reports whether sending req twice is harmless: the method is
// idempotent (RFC 9110, section 9.2.2), or the caller made it so with a key.
func repeatable(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace,
		http.MethodPut, http.MethodDelete:
		return true
	}
	return req.Header.Get("Idempotency-Key") != ""
}

// delay returns how long to wait before the next attempt. It reports false when
// waiting is pointless: the server asked for longer than we are willing to
// wait, or the context ends first.
func (t retryTransport) delay(ctx context.Context, attempt int, resp *http.Response) (time.Duration, bool) {
	var wait time.Duration
	if after, ok := retryAfter(resp); ok {
		if after > t.maxDelay {
			return 0, false
		}
		wait = after
	} else {
		// Full jitter: anywhere between zero and the exponential ceiling, so
		// clients that failed together do not come back together.
		ceiling := min(t.maxDelay, t.baseDelay<<attempt)
		wait = rand.N(ceiling + 1) // #nosec G404 -- jitter, not a secret
	}

	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		return 0, false
	}
	return wait, true
}

// retryAfter reads a Retry-After header, which is either a number of seconds
// or an HTTP date.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	value := resp.Header.Get("Retry-After")
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at)), true
	}
	return 0, false
}
