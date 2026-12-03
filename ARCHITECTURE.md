# Architecture

Notes for contributors. Everything below was verified against the `go.laravel.com` v0.1.0 source and docs, and the end-to-end behaviour against two Laravel Go applications (one with Inertia, one with `html/template` views) talking to a local stand-in for the SimpleStats API. The PHP client [laravel-client](https://github.com/simplestats-io/laravel-client) is the reference implementation, the [Rust client](https://github.com/simplestats-io/laravel-rust-client) the closest sibling; deviations are listed per section.

## Module layout

```
simplestats.go      Client (the laravel.Package), New, Option, Configure, ResolveVisitorProperties,
                    DetectBots, From, Register, Str::is patterns, FormatTime, report
config.go           Config (every key of simplestats-client.php), env reading, validation, redaction
contracts.go        TrackablePayment, Subscription, SubscriptionInterval, Person, User(), Visitor,
                    the optional model methods, model key and time by reflection
visit.go            trackingData, stored, storage (session or cache), the per-request visit state,
                    the outbox, length limits of values and properties
middleware.go       Track (visitor middleware), SessionLogins (login detection), request reading
beacon.go beacon.js pixel and script routes, beacon context
users.go            TrackUsers[U], Created/Updated listeners, trackUser, session user lookup
logins.go           TrackLogin, trackSessionLogin
payments.go         TrackPayments[P], listeners, trackPayment
custom.go           TrackCustomEvent, TrackCustomProperties
events.go           VisitorTracked, UserTracked, LoginTracked, PaymentTracked, CustomEventTracked,
                    CustomPropertiesTracked
api.go              endpoints, HTTP request, send/deliver/emit pipeline, outbox run, skip hints
jobs.go             sendAPIRequest (15 tries, laravel-client backoff)
pageviews.go        qualifier, in-process buffer, flush tick, sendPageViews (9 tries, about 22 h), pause
command.go          simplestats:status
internal/rules      ports of php-client src/Rules with the same fixed test vectors: VisitorHash, Host,
                    PagePath, page view header rules, TrackingCodes, the bot heuristic
internal/ip         IP resolution, public/private, blocked IPs and CIDR (v4 and v6), warning throttle
```

The public API is deliberately small (a v2 would need a new import path): `New` and its options, `Config`, `Track`, `SessionLogins`, `TrackLogin`, `TrackCustomEvent`, `TrackCustomProperties`, `CurrentVisitor`, `User`, `Visitor`, `Person`, `TrackablePayment`, `Subscription`, `SubscriptionInterval`, the six events, `FormatTime`, `Version`. The jobs are unexported; their `JobName` (`simplestats.send_api_request`, `simplestats.send_page_views`) and JSON field names are a contract with jobs already sitting in queues and must not change.

`export_test.go` aliases the jobs and a buffer accessor for the external tests (`package simplestats_test`).

## Wiring into an application

```go
// bootstrap/app.go
Packages: []laravel.Package{
	simplestats.New(
		simplestats.TrackUsers[models.User](),
		simplestats.TrackPayments[models.Payment](),
	),
},
```

For local development against a checkout, symlink the checkout into the app (for example to `packages/simplestats-io/laravel-go-client`) and add a `replace` to the app's `go.mod`:

```bash
go mod edit -require=github.com/simplestats-io/laravel-go-client@v0.0.0 \
  -replace=github.com/simplestats-io/laravel-go-client=./packages/simplestats-io/laravel-go-client
go mod tidy
```

`replace` only applies in the main module, so it never affects users; never commit one to this repository. A `go.work` file would work too, but `go mod tidy` ignores it and tries to download the unpublished module.

## Register

`Client.Register` may run more than once on the same value (Laravel does so when a test reads the migrations first), so it assigns everything from scratch:

1. Config from the environment (`configFromEnv`), then the `Configure` changes, then `validate` (unknown tracking storage or middleware group returns an error, which stops the app). `env.Bool` and `env.Value` record parse errors themselves, the framework refuses to start with them.
2. `app.Services(c)`: jobs, ticks, middleware and the public functions reach the client through `laravel.ServicesOf[*Client](ctx)`. The public functions and the middleware use `lookup`, which recovers the panic of a context without the package or without an application and then does nothing.
3. Always: the status command and both job types (jobs already queued keep running while tracking is disabled). A user or payment model without `TrackingID` and without a number, string or `fmt.Stringer` key (`model.KeyField`) makes `TrackUsers`/`TrackPayments` record an error that `Register` returns first, so the app refuses to start instead of sending `"id": null` forever.
4. Only while enabled: middleware, beacon routes, the page view tick, the listeners of `TrackUsers` and `TrackPayments`.

## Request flow

`Track` (appended to `web` and/or `api`, deduplicated) runs after `StartSession` and before the application's own middleware such as `auth.Session`, so the session is there but `auth.User` is not. `SessionLogins` is appended to `web` right after it, whatever the groups say.

1. Before `next`: request time (`date.Now`, UTC) and day, IP (`ip.Resolve` over `r.IP()` and the proxy headers), user agent (read raw, see below), visitor hash (`rules.VisitorHash` with `config.App.Key`, the raw `base64:...` string like PHP's `config('app.key')`), storage, own domains (`APP_URL` + `OwnDomains`), beacon context.
2. `shouldTrack` is laravel-client's `doTracking()`: GET, not session storage without a session, not a hotlinked beacon, request path and reported page not in `except`, IP not blocked, not speculative, not an unforwarded background request while the beacon is on, user agent present, no inconsistent Chromium headers, not in the storage yet, not a bot (last).
3. A skip hint for the referer stores `{skipped: true}` without an anchor. Otherwise the private IP warning (production only, once an hour per process) and `startVisit`: tracking codes (query, `X-<param>` header, beacon page query), referer (`document_referer`, `X-Document-Referer`, `Referer`, never an own domain), entry page (`?page=/...`, `X-Page`, beacon referer path, request path), visitor properties from the resolver. The attribution is stored with `anchor_hash` and `anchor_day`, the payload stays pending.
4. `next` runs with a `*visit` (hash, storage with the session pointer, pending visitor) and an `*outbox` in the context. Listeners get the context the application passed to `model.Create`, which is `r` or derived from it, so they see both.
5. After `next`: a still pending visitor is dropped for status >= 400 (and its storage entry forgotten), page views are observed, the outbox is closed and its work runs from one `r.Background` goroutine (`runOutbox`): the still pending visitor first, then everything tracked during the request in order, a session login of `SessionLogins` last. That goroutine carries a nil outbox, which makes `deliver` run inline there. The framework waits for background work during graceful shutdown, and in tests every request waits for it.

Tracking strings come from links anyone can craft and the session is a 4 KB cookie by default, so `startVisit` cuts the tracking codes, referer and entry page to 255 characters (what the backend's `Str::limit(..., 252)` keeps) and `limitProperties` keeps what `HasCustomProperties` stores: at most 50 properties (the validator's `max:50`, by name order), names and values cut to 252 characters, scalars and `encoding.TextMarshaler` only. It runs on resolver results, on merged visitor properties, on registration properties and in `TrackCustomProperties`.

### Ordering

`send` (the choke point of user, login, payment and custom event tracking) takes the pending visitor of the context first and hands it to `deliver` right away, then the event once its transaction committed, so the backend always knows the visitor before an event that references it. `deliver` appends to the request's outbox; a request without one (no `Track` or `SessionLogins` around it, or work started after the middleware closed it, such as the handler's own `r.Background`) goes through `laravel.Background`, which waits for the commit, runs off the request path and is awaited on shutdown; without a request (`web.RequestID(ctx) == ""`: commands, queue workers, tests calling `model.Create` directly) it runs inline. This matches laravel-client's `safeDefer`: on the `sync` queue the job and its HTTP call now run in the background goroutine instead of inside `model.Create`. PHP drops all deferred jobs of a 4xx/5xx response; here an event tracked by the handler before it failed is still sent, together with its visitor.

### Transactions

`send` wraps the delivery of the event in `db.AfterCommit`. Outside a transaction it runs immediately; inside, it waits for the outermost commit, runs outside the transaction and is dropped on rollback. The pending visitor is delivered before and outside that (`db.Outside`): the storage already marks it as tracked, so binding it to a transaction that rolls back would lose it for the day. The callback always returns nil and only reports: a returned error would be reported by `db.Transaction` as an `AfterCommitError` anyway, but it would also stop the application's own after-commit work registered later. Event listeners of the application run inside the delivered work, so their errors are reported and never fail the transaction. Model listeners (`laravel.Listen`) already wait for the commit on their own.

Every call into the application's model methods (`TrackingID`, `TrackingTime`, `TrackingGross`/`Net`/`Currency`, `TrackingSubscription`, `PassesTrackingCondition`, `WatchTrackingFields`) runs under `safely`, in the listeners, `TrackLogin`, the session login, `TrackCustomEvent` and `TrackCustomProperties`: a panic is reported and the model is skipped, never passed on into `model.Create`. A key that is nil at runtime (a nil pointer key) is reported and skipped too.

### Logins

Laravel Go has no login event: `auth.Login` and `auth.Attempt` only regenerate the session and store the user id under `session.UserIDKey` (`_auth.web.id`, an exported constant). `SessionLogins` compares that key before and after `next` and delivers the login: inside `Track` into `Track`'s outbox (so it goes after the visitor and the registration), otherwise into an outbox of its own that it runs after `next` the same way. So a login is tracked once, and logins are seen also when tracking runs in `api` only. The user is loaded with `model.Find[U]` (key parsed to the type of the model's key field), skipped when missing or when its condition fails. A remember-cookie login happens in `auth.Session`, inner to us, and is detected the same way.

`SessionLogins` also puts the session user id of the request start into the context; an `Updated` listener compares it with the user's model key (not `TrackingID()`, the session stores the model key) to set `add_login` (laravel-client asks `auth()->user()` there).

### Headers and the user agent

`net/http` keeps header bytes as they arrived. Referers and other headers are read with `strings.ToValidUTF8`, so a Latin-1 byte becomes U+FFFD instead of breaking the payload. The user agent is read raw: it is sent PHP-`urlencode`d, the wire format of every client (the backend decodes it), and the hash is built from the same bytes PHP hashes.

### Storage

Session key `simplestats.tracking` (one entry per session, the hash is ignored) or cache key `simplestats:tracking:<hash>` until midnight UTC in the default cache store. In session mode the hash later events reference is the stored `anchor_hash`, so it survives midnight and IP changes. Errors of the store are reported and read as "nothing stored". With session storage the data is only reachable inside a request (a job has no session).

## Jobs

`sendAPIRequest{Endpoint, Payload json.RawMessage}`: the payload is marshaled once at dispatch and kept as raw JSON, so large integer ids survive the queue's JSON round trip. 2xx handles the skip hints of `stats-visitor`; 4xx except 429 logs and returns `queue.Delete()`; attempt 15 logs and deletes; otherwise it logs the response when `LogErrors` is on and returns `queue.Release` with 5s, 10s, 60s, 600s, 1h, 12h, 24h (last repeats). Connection errors are never logged before the last attempt. Nothing is queued without an API token or while disabled.

A 4xx other than 429 logs "rejected", only the last attempt logs "failed after all retries".

Skip hints: only type `referer`, ttl capped at 7 days (the seconds are saturated and clamped before they become a `time.Duration`), cache key `simplestats:skip:referer:<sha256 prefix>`, the referer and its parent domains are checked. The check runs on the request goroutine against the default store, so a host longer than 253 bytes is not looked up at all, only the last 10 labels make candidates, and all candidates are read with one `cache.Many` (one round trip on stores implementing `cache.ManyStore`, such as redis; the database store falls back to one query per key, at most 9). Fail-open.

## Page views

- **Qualifier** (laravel-client `PageViewQualifier`): GET, not speculative (incl. `Precognition`), classified by `X-Livewire`, `X-Inertia` (not partial), `X-Livewire-Navigate`, `Turbo-Frame`, `X-Turbo-Request-Id`, `Hx-Request` + `Hx-Boosted`, else `rules.IsDocumentRequest`; the page must be a page path outside `except`; the route must not carry `go.laravel.com/auth.Authenticate`, `auth.RequireVerifiedEmail` or the request guard of `auth.Via` (`r.Route().Middleware` lists the route's middleware names as `<pkgpath>.<Type>`; `auth.Via` returns the unexported generic `via[U]`, named `go.laravel.com/auth.via[<U>]`, so names are compared up to `[`; `auth.Session[U]` only loads the user and is no requirement); 304 counts; else 2xx without 204/205, no attachment, Inertia needs `X-Inertia: true`, documents need HTML. Pings (beacon or forwarded page) only check method, speculation, status < 400, scope and the auth route. A forwarded page is cut at `#` and `?` before `rules.PagePath` and the `except` check.
- **Buffer** (`pageViewBuffer`, one per `Client`, guarded by a mutex): entries per (hash, minute, page), `n` capped at 1000, at most 10,000 entries; per visitor and UTC day a repeat of the last page does not count and at most 100 views count (state for at most 50,000 visitors, a hash of the last page only). Pages are cut at `?`/`#`, must start with `/`, are normalized with `rules.PagePath` and cut at 255 characters.
- **Flush**: tick `simplestats:flush-page-views` every minute with `When: host.IsServer()` and `RunOnShutdown`, registered only when page views are on at boot. Sealing sorts the entries and splits them into batches of at most 1000 entries and 48,000 bytes of JSON (like laravel-client's `MAX_BATCH_BYTES`), each with a UUIDv7 batch id fixed at sealing. A batch whose push fails stays pending with its id; pending views are capped at 10,000 (oldest dropped). Push errors are reported at most once per 5 minutes.
- **Job** `sendPageViews{BatchID, Views}`: payload `{batch_id, views: [{h,t,n,p}], meta: {mode: "worker"}}`, 9 tries with 5s, 10s, 60s, 600s, 1h, 3h, 6h, 12h (about 22 hours, well below the API's 72 hour batch id memory).
- **Pause**: a `pause` answer (seconds, clamped to 1 s .. 1 day before the multiplication) goes to the default cache store (`simplestats:page_views:paused_until`, Unix seconds) and to the buffer; the server reads it on its next tick and drops the buffer while paused. Without a shared cache store it only holds in the worker process (fail-open).
- Page views are off while tracking or `SIMPLESTATS_PAGE_VIEWS` is off and on the `sync` driver of the default queue connection.

## Status command

`simplestats:status [--skip-api]`: tracking, token, queue connection and driver, bot detection (heuristic or `DetectBots`), a trusted proxies hint (the proxies live in the HTTP kernel and are not visible to a command; on Laravel Cloud every proxy is trusted), page views (disabled / off on `sync` / enabled with pending jobs from `queue.From(ctx).Sizes` and an active pause), and the API check: `POST stats-views` with an empty batch, where 422 means reachable and token valid, 2xx with `pause` limit reached, 429 rate limited, 401/403 token rejected, 404 outdated server, a transport error not reachable. Any failure exits with status 1 (`console.ExitError`).

## Bot detection

`rules.IsBot` is the heuristic of the Rust client, with its test vectors: empty and oversized (> 1024 bytes) user agents, `headless` in any case, named bots and library signatures as substrings, generic tokens as whole words (so `CUBOT_X30` is a phone), an unlisted `<name>bot/<version>`, and anything that neither starts with `Mozilla/` or `Opera/` nor carries `CFNetwork/` or `Dalvik/`. `DetectBots` replaces the heuristic; empty and oversized user agents never reach it. There is no maintained, permissively licensed Go port of Matomo's device detector (the existing ones are outdated and Matomo's regex data is LGPL), so none is bundled.

## Testing

The tests build an application per test with `laraveltest.New`, SQLite in memory, `RefreshDatabase` and two fixture tables (users, payments), and use the framework fakes: `queuetest.New` (jobs are decoded from the fake's records), `eventtest.New`, `httpclienttest.New`, `client.Attempt` for single job attempts, `client.Tick` for the flush tick, `client.Command` for the status command, `Travel`/`TravelTo`/`Freeze` for days and minutes. Requests come from `192.0.2.1` unless `WithIP` is used, and the test client sends `Sec-Fetch-Site: same-origin`. The test database transaction is the base level: `db.AfterCommit` runs immediately in tests unless the test opens its own `db.Transaction`.

```bash
gofmt -l .
go vet ./...
staticcheck ./...
go test -race ./...
```

## Deviations from the PHP and Rust clients

- Configuration through `simplestats.New(...)` options and env variables instead of a config file or a config section; lists can be set from env (comma-separated). An invalid value stops the app at startup.
- Optional model methods found by type assertion (`TrackingID`, `TrackingTime`, `PassesTrackingCondition`, `WatchTrackingFields`, `TrackingProperties`, `TrackingSubscription`) instead of contracts or traits with defaults; defaults come from the model's key field and its `CreatedAt` field by reflection.
- Amounts are `int64` cents.
- Routes behind `auth.Authenticate` are excluded from page views like in PHP (the Rust framework exposes no route middleware).
- Page view buffer per `Client` instead of a process-wide static (one per application, tests are isolated).
- The bot heuristic plus an app hook instead of an optional device detector.
- `CF-Connecting-IP`, `True-Client-IP` and `X-Real-IP` are read from any peer with a private address, like PHP; they are spoofable through a proxy that passes them on (README security note). `X-Forwarded-For` only counts through the framework's trusted proxies. Blocked plain addresses are compared parsed, so any IPv6 spelling matches.
- An empty query value (`?utm_source=`) falls through to the `X-` header, like PHP's `??` behind Laravel's global `ConvertEmptyStringsToNull`.
- Everything else (UTC days, proxies, sessionless requests, transactions, empty token, `{}` for empty properties, beacon without `/api` prefix when `api` is the first group) matches the Rust client.
