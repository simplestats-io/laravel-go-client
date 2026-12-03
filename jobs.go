package simplestats

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"go.laravel.com/queue"
)

// apiBackoff retries frequently at first (5s, 10s, 60s, ...), then once per day, which gives
// roughly one week to resolve a major outage. The last entry repeats.
var apiBackoff = []time.Duration{
	5 * time.Second, 10 * time.Second, time.Minute, 10 * time.Minute, time.Hour, 12 * time.Hour, 24 * time.Hour,
}

const apiTries = 15

// sendAPIRequest is one API call, as laravel-client's SendApiRequest.
type sendAPIRequest struct {
	Endpoint string          `json:"endpoint"`
	Payload  json.RawMessage `json:"payload"`
}

func (sendAPIRequest) JobName() string { return "simplestats.send_api_request" }

func (sendAPIRequest) JobOptions() queue.Options {
	return queue.Options{Tries: apiTries, Timeout: 30 * time.Second}
}

func (j sendAPIRequest) Handle(ctx context.Context) error {
	c, ok := lookup(ctx)
	if !ok {
		return nil
	}

	res, err := c.post(ctx, j.Endpoint, j.Payload)
	if err == nil && res.Successful() {
		c.succeeded(ctx, j.Endpoint, res.Body)

		return nil
	}

	status := 0
	if err == nil {
		status = res.Status
	}
	attempt := queue.AttemptOf(ctx).Number()

	// A 4xx means the API rejected the request itself (quota reached, invalid token, invalid
	// payload), so retrying can't help and would pile requests up until they drain with a stale
	// timestamp. 429 is temporary and stays on the backoff path.
	if rejected(status) {
		slog.WarnContext(ctx, "SimpleStats API rejected the request.", "route", j.Endpoint, "status", status)

		return queue.Delete()
	}
	if attempt >= apiTries {
		slog.WarnContext(ctx, "SimpleStats API request failed after all retries.", "route", j.Endpoint, "status", status)

		return queue.Delete()
	}

	if status != 0 && c.config.LogErrors {
		slog.ErrorContext(ctx, "SimpleStats API request failed.", "route", j.Endpoint, "status", status, "body", res.Text(), "attempt", attempt)
	}

	return queue.Release(backoff(apiBackoff, attempt))
}

func rejected(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusTooManyRequests
}

// backoff is the wait before the next attempt, by attempt number (1-based); the last entry
// repeats.
func backoff(ladder []time.Duration, attempt int) time.Duration {
	return ladder[min(max(attempt, 1), len(ladder))-1]
}

type panicError struct {
	value any
}

func (e *panicError) Error() string {
	return fmt.Sprintf("panic: %v", e.value)
}
