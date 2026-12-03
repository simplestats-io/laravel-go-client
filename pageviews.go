package simplestats

import (
	"cmp"
	"context"
	"encoding/json"
	"hash/maphash"
	"iter"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/queue"
	"go.laravel.com/str"
	"go.laravel.com/web"

	"github.com/simplestats-io/laravel-go-client/internal/rules"
)

// Page views: which requests count, the in-process buffer, the minute batches and the
// sendPageViews job. The web server is a long-running process, so it buffers the views of its
// own requests and a tick seals the buffer once a minute into batches with a fixed batch id
// (laravel-client buffers in the queue worker instead). Every server process buffers and sends
// its own views.

const (
	flushTick     = "simplestats:flush-page-views"
	flushInterval = time.Minute
	// pauseCacheKey shares a pause answer of the API through the cache: the job that reads it
	// runs in a queue worker, the buffer lives in the server process.
	pauseCacheKey = "simplestats:page_views:paused_until"

	maxBatchEntries     = 1000   // the API rejects batches with more items
	maxBatchBytes       = 48_000 // keeps a job below the payload limits of beanstalkd and SQS
	maxPerVisitorDay    = 100
	maxBufferedEntries  = 10_000
	maxPendingViews     = 10_000
	maxViewsPerEntry    = 1000 // the API rejects an item with more views
	maxTrackedVisitors  = 50_000
	maxPageLength       = 255
	maxPause            = 24 * time.Hour
	reportEvery         = 5 * time.Minute
	secondsPerDay       = 86_400
	maxVisitorHashBytes = 64
)

// pageViewsStatus says whether page views are on.
type pageViewsStatus int

const (
	pageViewsEnabled pageViewsStatus = iota
	pageViewsDisabled
	// pageViewsOnSyncQueue: the sync driver runs every job inside the dispatching request, so
	// each batch would cost an HTTP call in a web request.
	pageViewsOnSyncQueue
)

func (c *Client) pageViewsStatus(appConfig *config.Config) pageViewsStatus {
	if !c.config.Enabled || !c.config.PageViews.Enabled {
		return pageViewsDisabled
	}

	if _, driver := queueConnection(appConfig); driver == "sync" {
		return pageViewsOnSyncQueue
	}

	return pageViewsEnabled
}

// queueConnection is the default queue connection and its driver. Jobs are dispatched without
// a connection, so they always go to the default one.
func queueConnection(appConfig *config.Config) (name, driver string) {
	name = appConfig.Queue.Default

	return name, appConfig.Queue.Connections[name].Driver
}

func (c *Client) pageViewsOn(ctx context.Context) bool {
	return c.pageViewsStatus(config.From(ctx)) == pageViewsEnabled
}

func (c *Client) registerPageViews(app *laravel.Registrar) {
	if c.pageViewsStatus(app.Config()) != pageViewsEnabled {
		return
	}

	// Only the server records views; RunOnShutdown sends what a stopping server still holds.
	app.Ticks(laravel.Tick{
		Name:          flushTick,
		Every:         flushInterval,
		RunOnShutdown: true,
		When:          func(host laravel.Host) bool { return host.IsServer() },
		Run: func(ctx context.Context) error {
			c.pageViews.flush(ctx, c.config.APIToken != "" && c.pageViewsOn(ctx), c.config.Queue)

			return nil
		},
	})
}

// qualifies is laravel-client's PageViewQualifier: whether a request of a tracked visitor is a
// page view, judged by its request headers, its route and the final response. page is the
// normalized request path.
func (c *Client) qualifies(r *web.Request, page string, status int, response http.Header) bool {
	if !c.pageViewsOn(r) || r.Method != http.MethodGet || isSpeculative(r.Header) {
		return false
	}

	kind, ok := classify(r.Header)
	if !ok || !c.inScope(page) || isAuthenticatedRoute(r) {
		return false
	}

	// The browser shows its cached copy, and a 304 carries no Content-Type.
	if status == http.StatusNotModified {
		return true
	}

	if !rules.IsSuccessfulStatus(status) {
		return false
	}

	if strings.Contains(strings.ToLower(response.Get("Content-Disposition")), "attachment") {
		return false
	}

	if kind == inertiaVisit {
		return response.Get("X-Inertia") == "true"
	}

	return rules.IsHTML(response.Get("Content-Type"))
}

// qualifiesPing is qualifies for an explicit ping (beacon request or a forwarded page): it
// reports a view of page, so its own response (pixel, JSON, 204) is not inspected, only its
// status.
func (c *Client) qualifiesPing(r *web.Request, page string, status int) bool {
	return c.pageViewsOn(r) &&
		r.Method == http.MethodGet &&
		!isSpeculative(r.Header) &&
		status < 400 &&
		c.inScope(page) &&
		!isAuthenticatedRoute(r)
}

// inScope: pages of non-page files and except paths never count.
func (c *Client) inScope(page string) bool {
	normalized, ok := rules.PagePath(page)

	return ok && !c.excluded(matchPath(normalized))
}

// isAuthenticatedRoute: logged-in app usage is no page view, so routes behind the auth
// middleware never count. Route middleware are named <pkgpath>.<type>; auth.Via returns the
// unexported generic via[U], named like go.laravel.com/auth.via[app/models.User].
func isAuthenticatedRoute(r *web.Request) bool {
	for _, name := range r.Route().Middleware {
		name, _, _ = strings.Cut(name, "[")
		switch name {
		case "go.laravel.com/auth.Authenticate",
			"go.laravel.com/auth.RequireVerifiedEmail",
			"go.laravel.com/auth.via":
			return true
		}
	}

	return false
}

// isSpeculative: browser speculation and Inertia prefetches never count, Inertia also
// prefetches on mount without any user action. Turbo's hover prefetch (X-Sec-Purpose) is
// deliberately not checked, in a Turbo 8 app nearly every mouse navigation is such a prefetch.
func isSpeculative(headers http.Header) bool {
	return rules.IsSpeculative(headers) || hasHeader(headers, "Precognition")
}

type visitKind int

const (
	documentVisit visitKind = iota
	inertiaVisit
)

func classify(headers http.Header) (visitKind, bool) {
	switch {
	case hasHeader(headers, "X-Livewire"):
		return 0, false
	case hasHeader(headers, "X-Inertia"):
		// partial reloads, deferred props, WhenVisible and infinite scroll
		return inertiaVisit, !hasHeader(headers, "X-Inertia-Partial-Component")
	case hasHeader(headers, "X-Livewire-Navigate"):
		return documentVisit, true
	case hasHeader(headers, "Turbo-Frame"):
		return 0, false
	case hasHeader(headers, "X-Turbo-Request-Id"):
		return documentVisit, true
	case hasHeader(headers, "Hx-Request"):
		return documentVisit, hasHeader(headers, "Hx-Boosted")
	}

	return documentVisit, rules.IsDocumentRequest(headers)
}

func hasHeader(headers http.Header, name string) bool {
	_, ok := headers[http.CanonicalHeaderKey(name)]

	return ok
}

// recordPageView buffers one view of page by the visitor, in the minute bucket of at (the
// request time, Unix seconds). hash must be the hash the visitor event was sent with, otherwise
// the API drops the view. Repeats of the visitor's last page and views beyond 100 a day don't
// count.
func (c *Client) recordPageView(ctx context.Context, hash, page string, at int64) {
	if c.config.APIToken == "" || !c.pageViewsOn(ctx) {
		return
	}

	c.pageViews.record(hash, page, at)
}

// view is one item of a stats-views batch: visitor hash, minute bucket (Unix seconds, UTC),
// number of views, page path.
type view struct {
	H string `json:"h"`
	T int64  `json:"t"`
	N int    `json:"n"`
	P string `json:"p"`
}

type viewKey struct {
	hash   string
	minute int64
	page   string
}

type batch struct {
	id    string
	views []view
}

type visitorDay struct {
	day      int64
	count    int
	lastPage uint64
}

// pageViewBuffer is laravel-client's PageViewBuffer and PageViewState in one, in process
// memory.
type pageViewBuffer struct {
	mu       sync.Mutex
	entries  map[viewKey]int
	pending  []batch
	visitors map[string]*visitorDay
	seed     maphash.Seed

	pausedUntil atomic.Int64
	lastReport  atomic.Int64
}

func newPageViewBuffer() *pageViewBuffer {
	return &pageViewBuffer{
		entries:  map[viewKey]int{},
		visitors: map[string]*visitorDay{},
		seed:     maphash.MakeSeed(),
	}
}

func (b *pageViewBuffer) record(hash, page string, at int64) {
	if hash == "" || len(hash) > maxVisitorHashBytes || b.isPaused(at) {
		return
	}

	page, ok := bufferedPagePath(page)
	if !ok {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.countVisitor(hash, floorDiv(at, secondsPerDay), page) {
		return
	}

	key := viewKey{hash: hash, minute: floorDiv(at, 60) * 60, page: page}
	views, exists := b.entries[key]
	if !exists && len(b.entries) >= maxBufferedEntries {
		return
	}
	b.entries[key] = min(views+1, maxViewsPerEntry)
}

// countVisitor counts one view unless it repeats the visitor's last counted page or the
// visitor reached the daily cap. Only a hash of the last page is kept, never the path.
func (b *pageViewBuffer) countVisitor(hash string, day int64, page string) bool {
	pageKey := maphash.String(b.seed, page)

	if _, known := b.visitors[hash]; !known && len(b.visitors) >= maxTrackedVisitors {
		for visitor, state := range b.visitors {
			if state.day < day {
				delete(b.visitors, visitor)
			}
		}
		if len(b.visitors) >= maxTrackedVisitors {
			clear(b.visitors)
		}
	}

	state, known := b.visitors[hash]
	switch {
	case !known:
		b.visitors[hash] = &visitorDay{day: day, count: 1, lastPage: pageKey}

		return true
	case state.day != day:
		*state = visitorDay{day: day}
	case state.count >= maxPerVisitorDay || state.lastPage == pageKey:
		return false
	}

	state.count++
	state.lastPage = pageKey

	return true
}

// flush seals the buffer into batches and queues them. A batch whose push fails stays pending
// with the same batch id and is pushed again on the next flush.
func (b *pageViewBuffer) flush(ctx context.Context, active bool, queueName string) {
	b.refreshPause(ctx)

	if !active || b.isPaused(date.Now(ctx).Unix()) {
		b.clear()

		return
	}

	b.seal()

	for {
		b.mu.Lock()
		if len(b.pending) == 0 {
			b.mu.Unlock()

			return
		}
		next := b.pending[0]
		b.pending = b.pending[1:]
		b.mu.Unlock()

		_, err := queue.OnQueue(queueName).Dispatch(ctx, sendPageViews{BatchID: next.id, Views: next.views})
		if err != nil {
			b.mu.Lock()
			b.pending = append([]batch{next}, b.pending...)
			b.mu.Unlock()
			b.report(ctx, err)

			return
		}
	}
}

// chunkBatches splits views at maxBatchEntries or maxBatchBytes of JSON, whichever comes first.
func chunkBatches(views []view) iter.Seq[[]view] {
	return func(yield func([]view) bool) {
		start, bytes := 0, 0
		for i, v := range views {
			encoded, _ := json.Marshal(v)
			size := len(encoded) + 1 // the comma between views
			if i > start && (bytes+size > maxBatchBytes || i-start >= maxBatchEntries) {
				if !yield(views[start:i]) {
					return
				}
				start, bytes = i, 0
			}
			bytes += size
		}
		if start < len(views) {
			yield(views[start:])
		}
	}
}

func (b *pageViewBuffer) seal() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.entries) == 0 {
		return
	}

	views := make([]view, 0, len(b.entries))
	for key, n := range b.entries {
		views = append(views, view{H: key.hash, T: key.minute, N: n, P: key.page})
	}
	clear(b.entries)

	slices.SortFunc(views, func(a, b view) int {
		return cmp.Or(cmp.Compare(a.T, b.T), cmp.Compare(a.H, b.H), cmp.Compare(a.P, b.P))
	})

	for chunk := range chunkBatches(views) {
		b.pending = append(b.pending, batch{id: str.UUID7(), views: chunk})
	}

	total := 0
	for _, pending := range b.pending {
		total += len(pending.views)
	}
	for total > maxPendingViews && len(b.pending) > 1 {
		total -= len(b.pending[0].views)
		b.pending = b.pending[1:]
	}
}

func (b *pageViewBuffer) clear() {
	b.mu.Lock()
	defer b.mu.Unlock()

	clear(b.entries)
	b.pending = nil
}

// pauseFor stops counting and sending for seconds (at most a day), in this process right away
// and in the others once their next flush reads the cache.
func (b *pageViewBuffer) pauseFor(ctx context.Context, seconds int64) {
	pause := time.Duration(min(max(seconds, 1), int64(maxPause/time.Second))) * time.Second
	until := date.Now(ctx).Add(pause).Unix()

	b.raisePause(until)
	b.clear()

	// Without a shared cache the pause still holds for this process.
	_ = cache.Put(ctx, pauseCacheKey, until, pause)
}

func (b *pageViewBuffer) raisePause(until int64) {
	for {
		current := b.pausedUntil.Load()
		if until <= current || b.pausedUntil.CompareAndSwap(current, until) {
			return
		}
	}
}

func (b *pageViewBuffer) isPaused(now int64) bool {
	return b.pausedUntil.Load() > now
}

func (b *pageViewBuffer) refreshPause(ctx context.Context) {
	if until, found, err := cache.Get[int64](ctx, pauseCacheKey); err == nil && found {
		b.raisePause(until)
	}
}

// isPausedShared reports whether a pause holds, after reading the shared one from the cache.
func (b *pageViewBuffer) isPausedShared(ctx context.Context) bool {
	b.refreshPause(ctx)

	return b.isPaused(date.Now(ctx).Unix())
}

// report runs in every tick, a broken setup must not flood the error tracker with one report a
// minute.
func (b *pageViewBuffer) report(ctx context.Context, err error) {
	now := date.Now(ctx).Unix()
	last := b.lastReport.Load()
	if last != 0 && now-last < int64(reportEvery/time.Second) {
		return
	}

	if b.lastReport.CompareAndSwap(last, now) {
		report(ctx, err)
	}
}

// bufferedPagePath is the path without query and fragment, normalized like the backend does
// it, cut to 255 characters.
func bufferedPagePath(page string) (string, bool) {
	page = withoutQuery(page)
	if !strings.HasPrefix(page, "/") {
		return "", false
	}

	page, ok := rules.PagePath(page)
	if !ok {
		return "", false
	}

	if utf8.RuneCountInString(page) > maxPageLength {
		page = string([]rune(page)[:maxPageLength])
	}

	return page, true
}

func floorDiv(a, b int64) int64 {
	quotient := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		quotient--
	}

	return quotient
}

// pageViewBackoff gives about 22 hours in total. The API keeps batch ids for 72 hours, so a
// retry can never be booked twice, and views do not trickle into old buckets.
var pageViewBackoff = []time.Duration{
	5 * time.Second, 10 * time.Second, time.Minute, 10 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour,
}

const pageViewTries = 9

// sendPageViews is a sealed batch of buffered page views (meta.mode worker, the mode of
// laravel-client's buffered batches). The batch id is fixed when the batch is sealed, so every
// retry and every duplicate delivery of the queue carries the same id and the API books the
// batch only once.
type sendPageViews struct {
	BatchID string `json:"batch_id"`
	Views   []view `json:"views"`
}

func (sendPageViews) JobName() string { return "simplestats.send_page_views" }

func (sendPageViews) JobOptions() queue.Options {
	return queue.Options{Tries: pageViewTries, Timeout: 30 * time.Second}
}

func (j sendPageViews) payload() map[string]any {
	return map[string]any{
		"batch_id": j.BatchID,
		"views":    j.Views,
		"meta":     map[string]any{"mode": "worker"},
	}
}

func (j sendPageViews) Handle(ctx context.Context) error {
	c, ok := lookup(ctx)
	if !ok || c.pageViews.isPausedShared(ctx) {
		return nil
	}

	res, err := c.post(ctx, endpointViews, j.payload())
	if err == nil && res.Successful() {
		if pause, ok := pauseSeconds(res.Body); ok {
			c.pageViews.pauseFor(ctx, pause)
		}

		return nil
	}

	status := 0
	if err == nil {
		status = res.Status
	}
	attempt := queue.AttemptOf(ctx).Number()

	// 4xx except 429: the API rejected the batch itself, a retry cannot help.
	if rejected(status) {
		slog.WarnContext(ctx, "SimpleStats API rejected the page views.", "route", endpointViews, "status", status)

		return queue.Delete()
	}
	if attempt >= pageViewTries {
		slog.WarnContext(ctx, "SimpleStats page views could not be sent after all retries.", "route", endpointViews, "status", status)

		return queue.Delete()
	}

	if status != 0 && c.config.LogErrors {
		slog.ErrorContext(ctx, "SimpleStats API request failed.", "route", endpointViews, "status", status, "body", res.Text(), "attempt", attempt)
	}

	return queue.Release(backoff(pageViewBackoff, attempt))
}

// pauseSeconds reads the pause of a stats-views answer leniently: a number or a numeric string
// of seconds.
func pauseSeconds(body []byte) (int64, bool) {
	var response map[string]any
	if json.Unmarshal(body, &response) != nil {
		return 0, false
	}

	seconds, ok := seconds(response["pause"])

	return seconds, ok && seconds > 0
}
