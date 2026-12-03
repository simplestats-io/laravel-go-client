package simplestats

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/session"
	"go.laravel.com/web"

	"github.com/simplestats-io/laravel-go-client/internal/ip"
	"github.com/simplestats-io/laravel-go-client/internal/rules"
)

// Track is the visitor tracking middleware, the counterpart of laravel-client's CheckTracking.
// Register appends it to the groups in SIMPLESTATS_MIDDLEWARE_GROUPS; an application removes it
// with m.Remove(simplestats.Track{}).
type Track struct{}

// Handle tracks the visitor of the request, once per day, and counts its page views.
func (Track) Handle(r *web.Request, next web.Next) *web.Response {
	c, ok := lookup(r)
	if !ok || !c.config.Enabled {
		return next(r)
	}

	return c.track(r, next)
}

// SessionLogins detects logins through the session guard, which dispatches no login event: a
// user that is in the session after the request but was not before logged in during it.
// Register appends it to the web group whatever SIMPLESTATS_MIDDLEWARE_GROUPS says. Inside Track
// the login joins Track's outbox, which sends it after the request's visitor.
type SessionLogins struct{}

type sessionUserKey struct{}

// Handle remembers who was logged in when the request started and tracks a login that happened
// during it.
func (SessionLogins) Handle(r *web.Request, next web.Next) *web.Response {
	c, ok := lookup(r)
	if !ok || !c.config.Enabled || !r.HasSession() {
		return next(r)
	}

	s := r.Session()
	before := sessionUserID(s)
	if before != "" {
		r = r.WithContext(context.WithValue(r, sessionUserKey{}, before))
	}

	o, _ := r.Value(outboxKey{}).(*outbox)
	owner := o == nil
	if owner {
		o = &outbox{}
		r = r.WithContext(withOutbox(r, o))
	}

	res := next(r)

	if after := sessionUserID(s); after != "" && after != before {
		c.deliver(r, func(ctx context.Context) {
			c.trackSessionLogin(ctx, after)
		})
	}

	if owner {
		c.runOutbox(r, nil, nil, o.close())
	}

	return res
}

func sessionUserID(s *session.Session) string {
	value := s.Get(session.UserIDKey)
	if value == nil {
		return ""
	}

	if id, ok := value.(string); ok {
		return id
	}

	return keyString(value)
}

// sessionUser is the id of the user who was logged in when the request started.
func sessionUser(ctx context.Context) string {
	id, _ := ctx.Value(sessionUserKey{}).(string)

	return id
}

// requestInfo is what the middleware reads from the request.
type requestInfo struct {
	method           string
	path             string
	host             string
	query            url.Values
	headers          http.Header
	hasSessionCookie bool
}

func newRequestInfo(r *web.Request, s *session.Session) requestInfo {
	hasCookie := false
	if s != nil {
		_, err := r.Cookie(config.From(r).Session.Cookie)
		hasCookie = err == nil
	}

	return requestInfo{
		method:           r.Method,
		path:             r.URL.Path,
		host:             r.Host,
		query:            r.URL.Query(),
		headers:          r.Header,
		hasSessionCookie: hasCookie,
	}
}

// header reads a header lossily: bytes outside UTF-8 (obs-text, often Latin-1 in user agents and
// referers) are replaced instead of losing the whole header and with it the visitor.
func (info *requestInfo) header(name string) string {
	return strings.ToValidUTF8(info.headers.Get(name), "�")
}

// input is a query value as Laravel's input() sees it: the last one of a repeated name.
func (info *requestInfo) input(name string) string {
	return rules.LastValue(info.query, name)
}

// forwardedPage is the page a headless or beacon request reports. page is also the pagination
// parameter (?page=2), so only a path counts.
func (info *requestInfo) forwardedPage() string {
	if page := info.input("page"); strings.HasPrefix(page, "/") {
		return page
	}

	return info.header("X-Page")
}

// page is the entry page: a forwarded page, else the page embedding the beacon (which itself
// is never an entry page), else the request path.
func (info *requestInfo) page(beacon *beaconContext) string {
	if page := info.forwardedPage(); page != "" {
		return page
	}

	if beacon != nil {
		return beacon.page
	}

	return info.path
}

// tracking holds one request's view of the visitor.
type tracking struct {
	client     *Client
	request    *web.Request
	info       requestInfo
	storage    storage
	beacon     *beaconContext
	ownDomains []string
	ip         string
	userAgent  string
	hash       string
}

func (c *Client) track(r *web.Request, next web.Next) *web.Response {
	// Captured once, so the visitor day is the one the hash was built with.
	now := date.Now(r).UTC()
	day := now.Format("2006-01-02")
	appConfig := config.From(r)

	var s *session.Session
	if r.HasSession() {
		s = r.Session()
	}

	t := &tracking{
		client:     c,
		request:    r,
		info:       newRequestInfo(r, s),
		storage:    storage{kind: c.config.TrackingStorage, session: s},
		ownDomains: append([]string{appConfig.App.URL}, c.config.OwnDomains...),
		ip:         ip.Resolve(r.IP(), r.Header),
	}
	// Read raw, not lossily: the hash and the sent user agent must match the other clients' for
	// the same bytes (PHP keeps obs-text such as Latin-1 as is).
	t.userAgent = t.info.headers.Get("User-Agent")
	t.hash = rules.VisitorHash(t.ip, t.userAgent, day, appConfig.App.Key)
	t.beacon = c.beaconContextOf(&t.info, t.ownDomains)

	skipped := false
	var payload map[string]any

	if t.shouldTrack() {
		if shouldSkip(r, "referer", t.referer()) {
			// Handled but without an anchor, so the visitor's next requests (same hash, no
			// external referer anymore) stay untracked and count no page views.
			t.storage.put(r, t.hash, stored{Skipped: true})
			skipped = true
		} else {
			c.warnAboutPrivateIP(r, t.ip)
			payload = t.startVisit(now, day)
		}
	}

	// The payload stays pending in the request's context: a registration, login or payment
	// tracked by the handler queues it before its own job, otherwise the backend would process
	// that event before its visitor and could not link them.
	v := &visit{hash: t.contextHash(), storage: t.storage, pendingVisitor: payload}
	o := &outbox{}
	res := next(r.WithContext(withOutbox(withVisit(r, v), o)))

	status := res.Status
	if status == 0 {
		status = http.StatusOK
	}

	// Unless the handler already sent it, never for error pages, otherwise a person landing on
	// one would be skipped for the rest of the day.
	if payload != nil && status >= 400 && v.takeVisitor() != nil {
		t.storage.forget(r, t.hash)
	}

	if !skipped {
		t.observePageView(status, res.Header, now, day)
	}

	// Whatever the handler tracked is sent too: PHP drops the deferred jobs of an error response,
	// but a registration or payment of a failing request still happened.
	c.runOutbox(r, v, v.takeVisitor(), o.close())

	return res
}

// contextHash is the hash registrations, events and payments reference. In session mode it is
// the hash the visitor event was sent with, also after midnight or an IP change. The cache is
// keyed by the computed hash, so both are always equal there.
func (t *tracking) contextHash() string {
	if t.storage.kind == CacheStorage {
		return t.hash
	}

	if value, ok := t.storage.get(t.request, t.hash); ok && value.AnchorHash != "" {
		return value.AnchorHash
	}

	return t.hash
}

// shouldTrack is laravel-client's doTracking(), with the cheap checks first and the bot
// detection last.
func (t *tracking) shouldTrack() bool {
	return t.info.method == http.MethodGet &&
		!t.storage.lacksSession() &&
		!(t.beacon != nil && t.beacon.hotlinked) &&
		!t.inExcept(t.info.page(t.beacon)) &&
		!ip.IsBlocked(t.ip, t.client.config.BlockedIPs) &&
		!rules.IsSpeculative(t.info.headers) &&
		!t.isUnforwardedBackgroundRequest() &&
		t.userAgent != "" &&
		!rules.HasInconsistentBrowserHeaders(t.userAgent, t.info.headers) &&
		!t.storage.has(t.request, t.hash) &&
		!t.client.isBot(t.userAgent)
}

func (c *Client) isBot(userAgent string) bool {
	if userAgent == "" || rules.IsOversizedUserAgent(userAgent) {
		return true
	}

	if c.botDetector != nil {
		return c.botDetector(userAgent)
	}

	return rules.IsBot(userAgent)
}

// isUnforwardedBackgroundRequest: with the beacon enabled, a browser fetch or XHR (often an
// SPA's "who is logged in?" call that arrives before the beacon's first ping) only starts a
// visit when it forwards the page, otherwise it would take the entry page and the campaign
// parameters away.
func (t *tracking) isUnforwardedBackgroundRequest() bool {
	return t.beacon == nil &&
		t.client.config.Beacon.Enabled &&
		t.info.header("Sec-Fetch-Dest") == "empty" &&
		t.info.forwardedPage() == ""
}

// inExcept checks the request path and the reported page: beacon and forwarded requests stand
// in for their page, so an excluded page must not be counted through them either.
func (t *tracking) inExcept(page string) bool {
	if t.client.excluded(matchPath(t.info.path)) {
		return true
	}

	if page == "" {
		return false
	}

	return t.client.excluded(matchPath(withoutQuery(page)))
}

// withoutQuery cuts the query and the fragment off a forwarded page (X-Page, ?page=), which
// reports the browser's full location.
func withoutQuery(page string) string {
	page, _, _ = strings.Cut(page, "#")
	page, _, _ = strings.Cut(page, "?")

	return page
}

// referer is the bare host of the forwarded document referer or the Referer header, unless it
// is an own domain.
func (t *tracking) referer() string {
	raw := t.info.input("document_referer")
	if raw == "" {
		raw = t.info.header("X-Document-Referer")
	}
	if raw == "" {
		raw = t.info.header("Referer")
	}

	referer := rules.Host(raw)
	if referer == "" || rules.IsOwnHost(referer, t.ownDomains) {
		return ""
	}

	return referer
}

// trackingCode reads the first non-empty parameter of a code from the query, an X-<param>
// header, or the query of the page embedding the beacon. An empty query value falls through to
// the header like laravel-client's ?? chain does in a Laravel app, whose global
// ConvertEmptyStringsToNull middleware turns ?utm_source= into null (document_referer too).
func (t *tracking) trackingCode(params []string) string {
	for _, param := range params {
		value := t.info.input(param)
		if value == "" {
			value = t.info.header("X-" + strings.ReplaceAll(param, "_", "-"))
		}
		if value == "" && t.beacon != nil {
			value = rules.LastValue(t.beacon.query, param)
		}

		if !rules.IsEmptyValue(value) {
			return value
		}
	}

	return ""
}

// startVisit stores the attribution for the day and returns the visitor payload to send once
// the response turned out fine.
func (t *tracking) startVisit(now time.Time, day string) map[string]any {
	codes := t.client.config.TrackingCodes
	code := func(name string) string { return limit(t.trackingCode(codes[name]), maxValueLength) }

	data := trackingData{
		IP:         t.ip,
		UserAgent:  phpURLEncode(t.userAgent),
		Referer:    limit(t.referer(), maxValueLength),
		Source:     code("source"),
		Medium:     code("medium"),
		Campaign:   code("campaign"),
		Term:       code("term"),
		Content:    code("content"),
		Page:       limit(t.info.page(t.beacon), maxValueLength),
		Properties: t.client.resolveVisitorProperties(t.request),
	}

	t.storage.put(t.request, t.hash, stored{trackingData: data, AnchorHash: t.hash, AnchorDay: day})

	return visitorPayload(t.hash, data, now)
}

func (c *Client) resolveVisitorProperties(r *web.Request) map[string]any {
	if c.visitorProperties == nil {
		return map[string]any{}
	}

	resolved, err := callResolver(func() (map[string]any, error) { return c.visitorProperties(r) })
	if err != nil {
		report(r, err)

		return map[string]any{}
	}

	return limitProperties(resolved)
}

func callResolver(resolve func() (map[string]any, error)) (properties map[string]any, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			properties, err = nil, &panicError{value: recovered}
		}
	}()

	return resolve()
}

// observePageView counts a page view of a tracked visitor. Views only count on the day of the
// visitor event and always carry its hash, so the API can match them. Never tracked visitors
// have no anchor and therefore no views.
func (t *tracking) observePageView(status int, responseHeaders http.Header, now time.Time, day string) {
	c := t.client
	if !c.config.PageViews.Enabled || (t.beacon != nil && t.beacon.hotlinked) {
		return
	}

	page, ok := rules.PagePath(withoutQuery(t.info.page(t.beacon)))
	if !ok || page == "" {
		return
	}

	// A ping (beacon or forwarded page) reports a view of another page, so its own response
	// (pixel, JSON, 204) says nothing and is not inspected.
	var qualifies bool
	if t.beacon != nil || t.info.forwardedPage() != "" {
		qualifies = c.qualifiesPing(t.request, page, status)
	} else {
		qualifies = c.qualifies(t.request, page, status, responseHeaders)
	}

	if !qualifies {
		return
	}

	if value, ok := t.storage.get(t.request, t.hash); ok {
		if anchor := value.anchorOn(day); anchor != "" {
			c.recordPageView(t.request, anchor, page, now.Unix())
		}
	}
}

// warnAboutPrivateIP: a visitor with a private address in production almost always means a
// reverse proxy or load balancer the framework does not trust. It strips X-Forwarded-For then,
// so every visitor gets the proxy's address. Reading the stripped header ourselves would let any
// client spoof its address through it, so the fix is the application's m.Proxies. The vendor
// headers (CF-Connecting-IP, ...) were already tried by ip.Resolve and are spoofable themselves.
func (c *Client) warnAboutPrivateIP(ctx context.Context, address string) {
	parsed, ok := ip.Parse(address)
	if !ok || ip.IsPublic(parsed) || config.From(ctx).App.Env != config.Production {
		return
	}

	if c.proxyWarning.Claim(date.Now(ctx)) {
		slog.WarnContext(ctx, "[simplestats] Tracked a visitor with the private IP address "+address+". Your app runs behind a reverse proxy or load balancer that Laravel does not trust, so every visitor gets the proxy's address (visitors collapse into one, countries are wrong). Trust it in bootstrap/app.go: m.Proxies = []string{\"10.0.0.0/8\"}, see \"Trust your reverse proxy\" in the SimpleStats README.")
	}
}

// phpURLEncode is PHP's urlencode(), which every client applies to the user agent before
// sending it.
func phpURLEncode(value string) string {
	var encoded strings.Builder
	encoded.Grow(len(value))

	const hexDigits = "0123456789ABCDEF"
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.':
			encoded.WriteByte(c)
		case c == ' ':
			encoded.WriteByte('+')
		default:
			encoded.WriteByte('%')
			encoded.WriteByte(hexDigits[c>>4])
			encoded.WriteByte(hexDigits[c&15])
		}
	}

	return encoded.String()
}

func visitorPayload(hash string, data trackingData, now time.Time) map[string]any {
	properties := data.Properties
	if properties == nil {
		properties = map[string]any{}
	}

	return map[string]any{
		"visitor_hash":   hash,
		"ip":             nullable(data.IP),
		"user_agent":     nullable(data.UserAgent),
		"track_referer":  nullable(data.Referer),
		"track_source":   nullable(data.Source),
		"track_medium":   nullable(data.Medium),
		"track_campaign": nullable(data.Campaign),
		"track_term":     nullable(data.Term),
		"track_content":  nullable(data.Content),
		"page_entry":     nullable(data.Page),
		"properties":     properties,
		"time":           FormatTime(now),
	}
}

// nullable sends an empty value as JSON null.
func nullable(value string) any {
	if value == "" {
		return nil
	}

	return value
}
