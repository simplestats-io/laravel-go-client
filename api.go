package simplestats

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/httpclient"
	"go.laravel.com/queue"
	"go.laravel.com/web"
)

// The ingest endpoints, relative to the API URL. They are stored in queued jobs, so they must
// not change.
const (
	endpointVisitor          = "stats-visitor"
	endpointUser             = "stats-user"
	endpointLogin            = "stats-login"
	endpointPayment          = "stats-payment"
	endpointCustomEvent      = "stats-custom-event"
	endpointCustomProperties = "stats-custom-properties"
	endpointViews            = "stats-views"
)

// request is the base of every API call: bearer token, JSON, 5 second timeout.
func (c *Client) request() *httpclient.Client {
	return httpclient.Token(c.config.APIToken).
		AcceptJSON().
		Header("X-SimpleStats-Client-Version", Version).
		UserAgent("simplestats-laravel-go-client/" + Version).
		Timeout(5 * time.Second)
}

func (c *Client) post(ctx context.Context, endpoint string, body any) (*httpclient.Response, error) {
	url := strings.TrimRight(c.config.APIURL, "/") + "/" + endpoint

	return c.request().JSON(body).Post(ctx, url)
}

// send dispatches the application event, then queues the API request. A visitor of the
// current request that is still pending is queued first, so the backend always knows the
// visitor before the events that reference it.
func (c *Client) send(ctx context.Context, endpoint string, payload map[string]any, tracked any) {
	if !c.config.Enabled {
		return
	}

	if v := visitFrom(ctx); v != nil {
		if visitor := v.takeVisitor(); visitor != nil {
			// Not bound to the event's transaction: the storage already holds the visitor as
			// tracked, so a rollback would lose it for the rest of the day.
			c.deliver(db.Outside(ctx), func(ctx context.Context) {
				c.emit(ctx, endpointVisitor, visitor, VisitorTracked{Payload: visitor})
			})
		}
	}

	// Errors of the callback are only reported: a failing listener of the application or a
	// failing push must never fail the application's committed transaction, nor stop the
	// application's own after-commit work.
	err := db.AfterCommit(ctx, func(ctx context.Context) error {
		c.deliver(ctx, func(ctx context.Context) {
			c.emit(ctx, endpoint, payload, tracked)
		})

		return nil
	})
	report(ctx, err)
}

// deliver runs work off the request path, like laravel-client's deferred callbacks: in the
// request's outbox, else (a request without the package's middleware, or work started after
// the middleware finished) in a background goroutine. Without a request (commands, queue
// workers) it runs inline.
func (c *Client) deliver(ctx context.Context, work func(ctx context.Context)) {
	if o, ok := ctx.Value(outboxKey{}).(*outbox); ok {
		if o == nil {
			work(ctx)

			return
		}
		if o.add(work) {
			return
		}
	}

	if web.RequestID(ctx) != "" && inBackground(ctx, work) {
		return
	}

	work(ctx)
}

// inBackground runs work through laravel.Background, which waits for ctx's transaction and is
// awaited on shutdown. It reports false for a context without an application.
func inBackground(ctx context.Context, work func(ctx context.Context)) (started bool) {
	defer func() {
		if recover() != nil {
			started = false
		}
	}()

	laravel.Background(ctx, func(ctx context.Context) error {
		work(ctx)

		return nil
	})

	return true
}

// runOutbox runs the work of a request's outbox after its handler returned: the visitor first,
// then everything tracked during the request, in order.
func (c *Client) runOutbox(r *web.Request, v *visit, visitor map[string]any, work []func(ctx context.Context)) {
	if visitor == nil && len(work) == 0 {
		return
	}

	r.Background(func(ctx context.Context) error {
		if v != nil {
			ctx = withVisit(ctx, &visit{hash: v.hash, storage: v.storage})
		}
		ctx = withOutbox(ctx, nil)

		if visitor != nil {
			c.emit(ctx, endpointVisitor, visitor, VisitorTracked{Payload: visitor})
		}
		for _, w := range work {
			w(ctx)
		}

		return nil
	})
}

// emit dispatches the tracked event, then pushes the API request.
func (c *Client) emit(ctx context.Context, endpoint string, payload map[string]any, tracked any) {
	body, err := json.Marshal(payload)
	if err != nil {
		report(ctx, err)

		return
	}

	report(ctx, dispatchEvent(ctx, tracked))
	c.dispatch(ctx, endpoint, body)
}

func dispatchEvent(ctx context.Context, tracked any) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = &panicError{value: recovered}
		}
	}()

	return event.Dispatch(ctx, tracked)
}

// dispatch queues one API request on the configured queue. It does nothing while tracking is
// disabled or no API token is set.
func (c *Client) dispatch(ctx context.Context, endpoint string, body json.RawMessage) {
	if !c.config.Enabled || c.config.APIToken == "" {
		return
	}

	_, err := queue.OnQueue(c.config.Queue).Dispatch(ctx, sendAPIRequest{Endpoint: endpoint, Payload: body})
	report(ctx, err)
}

// succeeded handles what a successful response tells the client: the skip hints of
// stats-visitor. It never fails, the API already accepted the request.
func (c *Client) succeeded(ctx context.Context, endpoint string, body []byte) {
	if endpoint != endpointVisitor || len(body) == 0 {
		return
	}

	var response struct {
		Skip []map[string]any `json:"skip"`
	}
	if json.Unmarshal(body, &response) != nil {
		return
	}

	for _, rule := range response.Skip {
		kind, value, ttl, ok := parseSkipRule(rule)
		if !ok {
			continue
		}

		_ = cache.Put(ctx, skipKey(kind, value), true, ttl)
	}
}

// Skip hints remember values the API identified as referrer spam, so later visitors with that
// value cost neither a queue job nor an API call. Unknown types are ignored, the API may add
// more later. Fail-open both ways: a broken cache never blocks tracking or the host app.
const (
	skipCachePrefix = "simplestats:skip:"
	maxSkipTTL      = 7 * 24 * time.Hour
)

func parseSkipRule(rule map[string]any) (kind, value string, ttl time.Duration, ok bool) {
	kind, _ = rule["type"].(string)
	value, _ = rule["value"].(string)
	if kind != "referer" || value == "" {
		return "", "", 0, false
	}

	seconds, ok := seconds(rule["ttl"])
	if !ok || seconds <= 0 {
		return "", "", 0, false
	}

	return kind, value, time.Duration(min(seconds, int64(maxSkipTTL/time.Second))) * time.Second, true
}

// seconds reads a number of seconds from a JSON number or a numeric string, saturated to the
// int64 range (a float conversion out of range is platform dependent in Go).
func seconds(value any) (int64, bool) {
	var number float64
	switch v := value.(type) {
	case float64:
		number = v
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}

	switch {
	case math.IsNaN(number):
		return 0, false
	case number >= math.MaxInt64:
		return math.MaxInt64, true
	case number <= math.MinInt64:
		return math.MinInt64, true
	}

	return int64(number), true
}

// shouldSkip reports whether a hint covers value. A referer also matches a hint for one of its
// parent domains. It runs on the request, so it reads all candidates in one batch (one round
// trip on stores that support it) and never more than maxSkipLabels of them.
func shouldSkip(ctx context.Context, kind, value string) bool {
	if value == "" || len(value) > maxHostBytes {
		return false
	}

	candidates := skipCandidates(kind, strings.ToLower(value))
	keys := make([]string, len(candidates))
	for i, candidate := range candidates {
		keys[i] = skipKey(kind, candidate)
	}

	found, err := cache.Many[bool](ctx, keys...)

	return err == nil && len(found) > 0
}

const (
	// maxHostBytes is the longest valid DNS name.
	maxHostBytes = 253
	// maxSkipLabels: the API only flags registrable domains and their subdomains, a deeper
	// referer is attacker noise.
	maxSkipLabels = 10
)

func skipCandidates(kind, value string) []string {
	if kind != "referer" {
		return []string{value}
	}

	labels := strings.Split(value, ".")
	if len(labels) > maxSkipLabels {
		labels = labels[len(labels)-maxSkipLabels:]
	}

	candidates := make([]string, 0, len(labels))
	for start := 0; start < len(labels)-1; start++ {
		candidates = append(candidates, strings.Join(labels[start:], "."))
	}

	return candidates
}

func skipKey(kind, value string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(value)))

	return skipCachePrefix + kind + ":" + hex.EncodeToString(sum[:16])
}
