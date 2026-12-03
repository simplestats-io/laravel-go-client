package simplestats

import (
	"context"
	"encoding"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"go.laravel.com/cache"
	"go.laravel.com/date"
	"go.laravel.com/session"
)

// trackingData is a visitor's attribution, kept for the day in the session or the cache. The
// user agent is PHP-urlencoded, the wire format of every client: the backend decodes it.
type trackingData struct {
	IP         string         `json:"ip,omitempty"`
	UserAgent  string         `json:"user_agent,omitempty"`
	Referer    string         `json:"referer,omitempty"`
	Source     string         `json:"source,omitempty"`
	Medium     string         `json:"medium,omitempty"`
	Campaign   string         `json:"campaign,omitempty"`
	Term       string         `json:"term,omitempty"`
	Content    string         `json:"content,omitempty"`
	Page       string         `json:"page,omitempty"`
	Properties map[string]any `json:"properties,omitempty"`
}

// stored is what the storage holds per visitor: the attribution plus the hash and day the
// visitor event was sent with (page views and, in session mode, later events must reference
// that hash).
type stored struct {
	trackingData
	AnchorHash string `json:"anchor_hash,omitempty"`
	AnchorDay  string `json:"anchor_day,omitempty"`
	// Skipped marks a visitor with a referer the API flagged: handled for the day, never sent.
	Skipped bool `json:"skipped,omitempty"`
}

// anchorOn returns the hash of the visitor event, only on the day it was sent.
func (s *stored) anchorOn(day string) string {
	if s.AnchorDay != day {
		return ""
	}

	return s.AnchorHash
}

const (
	sessionKey     = "simplestats.tracking"
	cacheKeyPrefix = "simplestats:tracking:"
)

// storage is laravel-client's TrackingStorage: one entry per session, or one cache entry per
// daily visitor hash until the end of the (UTC) day. Errors of the store are reported and read
// as "nothing stored", tracking must never break the host app.
type storage struct {
	kind    TrackingStorage
	session *session.Session
}

// lacksSession is session storage on a request without a session (the api group): nothing
// could remember the visitor, so every request would count as a new one.
func (s storage) lacksSession() bool {
	return s.kind == SessionStorage && s.session == nil
}

func (s storage) get(ctx context.Context, hash string) (stored, bool) {
	if s.kind == SessionStorage {
		if s.session == nil {
			return stored{}, false
		}

		return s.session.Value[stored](sessionKey)
	}

	if hash == "" {
		return stored{}, false
	}

	value, found, err := cache.Get[stored](ctx, cacheKeyPrefix+hash)
	if err != nil {
		report(ctx, err)

		return stored{}, false
	}

	return value, found
}

func (s storage) has(ctx context.Context, hash string) bool {
	if s.kind == SessionStorage {
		if s.session == nil {
			return false
		}
		value, ok := s.session.Value[map[string]any](sessionKey)

		return ok && len(value) > 0
	}

	found, err := cache.Has(ctx, cacheKeyPrefix+hash)
	if err != nil {
		report(ctx, err)

		return false
	}

	return found
}

func (s storage) put(ctx context.Context, hash string, value stored) {
	if s.kind == SessionStorage {
		if s.session != nil {
			s.session.Put(sessionKey, value)
		}

		return
	}

	if err := cache.Put(ctx, cacheKeyPrefix+hash, value, untilMidnight(date.Now(ctx))); err != nil {
		report(ctx, err)
	}
}

func (s storage) forget(ctx context.Context, hash string) {
	if s.kind == SessionStorage {
		if s.session != nil {
			s.session.Forget(sessionKey)
		}

		return
	}

	if err := cache.Forget(ctx, cacheKeyPrefix+hash); err != nil {
		report(ctx, err)
	}
}

// untilMidnight is how long an entry is needed: the visitor hash changes at midnight UTC.
func untilMidnight(now time.Time) time.Duration {
	now = now.UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)

	return max(midnight.Sub(now), time.Second)
}

type visitKey struct{}

// visit is the tracked visitor of the current request, shared with the registration, login and
// custom event tracking of the same request through the context.
type visit struct {
	hash    string
	storage storage

	mu             sync.Mutex
	pendingVisitor map[string]any
}

func withVisit(ctx context.Context, v *visit) context.Context {
	return context.WithValue(ctx, visitKey{}, v)
}

func visitFrom(ctx context.Context) *visit {
	v, _ := ctx.Value(visitKey{}).(*visit)

	return v
}

// takeVisitor takes the visitor payload of the request if it was not queued yet, so whoever
// queues first (the middleware after the response, or an event tracked during the request)
// queues it.
func (v *visit) takeVisitor() map[string]any {
	v.mu.Lock()
	defer v.mu.Unlock()

	payload := v.pendingVisitor
	v.pendingVisitor = nil

	return payload
}

type outboxKey struct{}

// outbox collects the tracking work of one request in order. The middleware that opened it runs
// everything from one background goroutine once the handler returned, so the pushes (on the
// sync queue: the API calls) never delay the response and keep their order.
type outbox struct {
	mu     sync.Mutex
	work   []func(ctx context.Context)
	closed bool
}

// withOutbox puts o into ctx. A nil o makes deliver run work inline, for the goroutine that
// empties an outbox.
func withOutbox(ctx context.Context, o *outbox) context.Context {
	return context.WithValue(ctx, outboxKey{}, o)
}

// add appends work unless the outbox was emptied already.
func (o *outbox) add(work func(ctx context.Context)) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.closed {
		return false
	}
	o.work = append(o.work, work)

	return true
}

// close takes the collected work; later work no longer goes into the outbox.
func (o *outbox) close() []func(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.closed = true
	work := o.work
	o.work = nil

	return work
}

// storageFor is the tracking storage of ctx: the session of the current request, if the
// tracking middleware runs around it, or the cache.
func (c *Client) storageFor(ctx context.Context) storage {
	if v := visitFrom(ctx); v != nil {
		return v.storage
	}

	return storage{kind: c.config.TrackingStorage}
}

// currentVisitorHash is the visitor hash of the current request, "" outside the tracking
// middleware.
func currentVisitorHash(ctx context.Context) string {
	if v := visitFrom(ctx); v != nil {
		return v.hash
	}

	return ""
}

// trackingDataOf returns the stored attribution of a tracked visitor.
func (c *Client) trackingDataOf(ctx context.Context, hash string) (trackingData, bool) {
	if hash == "" {
		return trackingData{}, false
	}

	value, ok := c.storageFor(ctx).get(ctx, hash)
	if !ok || value.Skipped {
		return trackingData{}, false
	}

	return value.trackingData, true
}

// isTracked is laravel-client's isTrackedVisitor.
func (c *Client) isTracked(ctx context.Context, hash string) bool {
	return hash != "" && c.storageFor(ctx).has(ctx, hash)
}

// storeProperties merges custom properties into the stored visitor data (inherited on sign-up).
// A visitor that was never tracked gets nothing stored: that would stop it from being tracked.
func (c *Client) storeProperties(ctx context.Context, hash string, properties map[string]any) {
	s := c.storageFor(ctx)

	value, ok := s.get(ctx, hash)
	if !ok {
		return
	}

	merged := map[string]any{}
	maps.Copy(merged, value.Properties)
	maps.Copy(merged, properties)
	value.Properties = limitProperties(merged)

	s.put(ctx, hash, value)
}

// CurrentVisitor returns the visitor of the current request. ok is false outside a request
// that the tracking middleware handled.
func CurrentVisitor(ctx context.Context) (visitor Visitor, ok bool) {
	hash := currentVisitorHash(ctx)

	return Visitor{Hash: hash}, hash != ""
}

// The backend stores at most 255 characters of a tracking value (252 plus "...") and 252 of a
// custom property name or value, and rejects more than 50 properties. The tracking values come
// from links anyone can craft and are kept in the session, which is a 4 KB cookie by default,
// so they are cut before they are stored.
const (
	maxValueLength    = 255
	maxPropertyLength = 252
	maxProperties     = 50
)

// limit cuts value to length characters.
func limit(value string, length int) string {
	if len(value) <= length || utf8.RuneCountInString(value) <= length {
		return value
	}

	return string([]rune(value)[:length])
}

// limitProperties keeps what the backend would store of properties: scalar values (strings cut
// to 252 characters, text marshalers such as time.Time as their text), names cut to 252
// characters, at most 50 of them in name order.
func limitProperties(properties map[string]any) map[string]any {
	limited := make(map[string]any, min(len(properties), maxProperties))
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		if len(limited) == maxProperties {
			break
		}

		if value, ok := propertyValue(properties[name]); ok {
			limited[limit(name, maxPropertyLength)] = value
		}
	}

	return limited
}

func propertyValue(value any) (any, bool) {
	if marshaler, ok := value.(encoding.TextMarshaler); ok {
		text, err := marshaler.MarshalText()
		if err != nil {
			return nil, false
		}

		return limit(string(text), maxPropertyLength), true
	}

	v := indirect(reflect.ValueOf(value))
	switch v.Kind() {
	case reflect.String:
		return limit(v.String(), maxPropertyLength), true
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return v.Interface(), true
	}

	return nil, false
}
