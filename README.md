# SimpleStats for Laravel Go

[![Go Reference](https://pkg.go.dev/badge/github.com/simplestats-io/laravel-go-client.svg)](https://pkg.go.dev/github.com/simplestats-io/laravel-go-client)
[![Tests](https://github.com/simplestats-io/laravel-go-client/actions/workflows/tests.yml/badge.svg?branch=main)](https://github.com/simplestats-io/laravel-go-client/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/simplestats-io/laravel-go-client.svg?style=flat-square)](LICENSE)

This is the official client for [Laravel Go](https://laravel.com/go) to send tracking data to [https://simplestats.io](https://simplestats.io).

## Introduction

_**SimpleStats**_ is server-side **analytics for Laravel** that follows the whole funnel: from the first **visit**, through **registration**, to every **payment**, tied back to the [UTM](https://en.wikipedia.org/wiki/UTM_parameters) source or referrer that caused it. So you see not just traffic, but which **channels** actually drive **revenue**.

This package brings it to apps built on Laravel Go. It tracks the same data as our [PHP client](https://github.com/simplestats-io/laravel-client) and sends it to the same dashboard:

- **Visitors**, once per day, with UTM parameters, referrer, entry page, country and device.
- **Registrations** and **logins**, linked to the channel the user came from.
- **Payments**, one-time and recurring (MRR / ARR), attributed to the user's original channel.
- **Page views**, with views per visitor, bounce rate and top pages.
- **Custom events** and **custom properties** of users and visitors.

Everything runs on your server: no JavaScript snippet, no cookies of its own, no stored IP addresses, and ad blockers never see it.

![screenshot](https://simplestats.io/images/screenshot.png)

## Requirements

- Laravel Go 0.2 (`go.laravel.com`). Use version 1.0 of this package with Laravel Go 0.1.
- Go 1.27 or later
- A queue connection other than `sync` for page views (see [Queue](#queue))
- A SimpleStats project and its API token

## Installation

Create a Laravel Go app if you don't have one yet:

```bash
laravel new my-app --go
```

Add the package:

```bash
go get github.com/simplestats-io/laravel-go-client
```

The package is called `simplestats` in your code.

### Install the package

List the package in `bootstrap/app.go` and tell it which model your users are:

```go
// bootstrap/app.go
import (
	simplestats "github.com/simplestats-io/laravel-go-client"
	laravel "go.laravel.com"

	"app/models"
)

func Options() laravel.Options {
	return laravel.Options{
		Packages: []laravel.Package{
			simplestats.New(
				simplestats.TrackUsers[models.User](),
			),
		},
		// ...
	}
}
```

Your user model needs no methods: its key is the id SimpleStats knows the user by and its `CreatedAt` field the registration time.

### Add your API token

Create a project on [simplestats.io](https://simplestats.io) and put its API token into your `.env`:

```bash
SIMPLESTATS_API_TOKEN=your-project-token
```

### Trust your reverse proxy

Skip this step if your app answers requests directly or runs on Laravel Cloud. Behind nginx (Forge, Ploi, Herd), Docker, a load balancer or any other reverse proxy, tell Laravel Go which proxy to trust in `bootstrap/app.go`:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Proxies = []string{"127.0.0.1", "10.0.0.0/8"}
	// ...
},
```

List the addresses or networks of your proxies (`"*"` trusts every proxy, only safe when your proxy replaces any `X-Forwarded-For` header the client sent). Without it, Laravel Go removes `X-Forwarded-For` from every request, so every visitor gets your proxy's IP address: visitors collapse into one, countries are wrong, and `SIMPLESTATS_BLOCKED_IPS` cannot tell them apart. In production the package logs a warning (at most once an hour) when it tracks a visitor with a private IP address. `CF-Connecting-IP`, `True-Client-IP` and `X-Real-IP` are read without this setting, like in the PHP client (see the security note below). See [Trusting proxies](https://laravel.com/go/docs/middleware#trusting-proxies).

> **Security note:** when the connection comes from a private address (a proxy in front of your app), the package takes the visitor's IP from `CF-Connecting-IP`, `True-Client-IP` or `X-Real-IP`, whichever holds a public address first, like the PHP client does. Laravel Go does not strip these headers, so a client can set them whenever your proxy passes them through unchanged, and pick the IP that is tracked for it (country, `SIMPLESTATS_BLOCKED_IPS`, the daily visitor hash). Analytics only, nothing of your app's own security depends on it. If that matters to you, let your proxy remove or overwrite these headers (Cloudflare sets `CF-Connecting-IP` itself, nginx can `proxy_set_header X-Real-IP $remote_addr;`).

That's it. From the next request on, visitors, page views, registrations and logins are tracked. Keep a queue worker running (see [Queue](#queue)) and check your setup with:

```bash
laravel simplestats:status
```

## Tracking Users

Every created user of the type you passed to `TrackUsers[models.User]()` is tracked as a registration, attributed to the visitor of the current request. Logins of that type through the session guard (`auth.Login`, `auth.Attempt`, the remember cookie) are detected by a small middleware in the `web` group, no code needed (also when `SIMPLESTATS_MIDDLEWARE_GROUPS` is `api` only).

Registrations are tracked from the `model.Created` event, so create your users with `model.Create` (or `FirstOrCreate`, `UpdateOrCreate`, `CreateRelated`). `model.InsertMany`, `model.Upsert`, query builder inserts and writes with `event.Muted` dispatch no event and are not tracked. Pass the request (`r`) or a context derived from it to `model.Create`, so the registration is linked to the visitor.

The defaults use the model's key as id and its `CreatedAt` field as registration time. Add these methods to your model if it differs (value or pointer receivers). A model whose key is no number, string or `fmt.Stringer` needs `TrackingID`, otherwise the app refuses to start with an error naming the model:

```go
func (u *User) TrackingID() any { return u.UUID }

func (u *User) TrackingTime() time.Time { return u.RegisteredAt }
```

### Logins Through API Tokens

The middleware only sees logins that happen in a session. Track token or API logins yourself:

```go
simplestats.TrackLogin(r, &user)
```

### Track a User Only Once a Condition Holds

To count a registration only after, for example, the email is verified, add `PassesTrackingCondition` and `WatchTrackingFields` (the columns the condition depends on). A user created while the condition fails is tracked by the update that changes one of these columns and makes it pass, and its logins are skipped until then:

```go
func (u *User) PassesTrackingCondition() bool {
	return u.EmailVerifiedAt != nil
}

func (u *User) WatchTrackingFields() []string {
	return []string{"email_verified_at"}
}
```

Only updates that change one of these columns can track the user, so other updates never track it twice. Updates must go through `model.Update` or `model.Save` to dispatch the `model.Updated` event.

## Tracking Payments

Laravel Go has no Cashier, so there are no payment provider adapters. Implement the `TrackablePayment` interface on the model where you store your payments instead. That works with any provider: Stripe, Paddle, Mollie or your own invoicing.

Register the payment model in `bootstrap/app.go`:

```go
simplestats.New(
	simplestats.TrackUsers[models.User](),
	simplestats.TrackPayments[models.Payment](),
),
```

And implement the interface. Amounts are in **cents** ($1 = 100), the currency is an **ISO-4217** code:

```go
// models/payment.go
package models

import (
	"context"
	"errors"
	"time"

	simplestats "github.com/simplestats-io/laravel-go-client"
	"go.laravel.com/model"
)

type Payment struct {
	ID          int64     `json:"id"`
	UserID      *int64    `json:"user_id"`
	VisitorHash *string   `json:"visitor_hash"`
	Gross       int64     `json:"gross"`
	Net         int64     `json:"net"`
	Currency    string    `json:"currency"`
	Status      string    `json:"status"`
	Plan        *string   `json:"plan"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TrackingPerson returns who paid: a user gets the payment attributed to its registration, a
// visitor (guest checkout) to its visit.
func (p *Payment) TrackingPerson(ctx context.Context) (simplestats.Person, error) {
	switch {
	case p.UserID != nil:
		user, err := model.Find[User](ctx, *p.UserID)
		if err != nil {
			return nil, err
		}

		return simplestats.User(&user), nil
	case p.VisitorHash != nil:
		return simplestats.Visitor{Hash: *p.VisitorHash}, nil
	}

	return nil, errors.New("payment without a person")
}

func (p *Payment) TrackingGross() int64     { return p.Gross }
func (p *Payment) TrackingNet() int64       { return p.Net }
func (p *Payment) TrackingCurrency() string { return p.Currency }

// Optional: a recurring payment, for MRR and ARR. nil (or no method) is a one-time payment.
func (p *Payment) TrackingSubscription() *simplestats.Subscription {
	if p.Plan == nil {
		return nil
	}

	return &simplestats.Subscription{Plan: *p.Plan, Interval: simplestats.Month}
}

// Optional: wait until the payment is completed.
func (p *Payment) PassesTrackingCondition() bool { return p.Status == "paid" }

func (p *Payment) WatchTrackingFields() []string { return []string{"status"} }
```

`simplestats.Month`, `simplestats.Quarter` and `simplestats.Year` are the intervals. If your provider reports billing cycles like "3 months", `simplestats.IntervalFromBillingCycle("month", 3)` maps them (`false` for cycles without a matching interval, which are then tracked as one-time payments).

`TrackingID` (default: the model's key) and `TrackingTime` (default: `CreatedAt`) can be added like on the user model. If `TrackingPerson` returns an error, the error is reported and the payment is still tracked, just without attribution.

To store the visitor of a guest checkout, take its hash from the current request with `simplestats.CurrentVisitor(r)` (`ok` is true when the middleware handled the request).

## Custom Events and Properties

Track any event of a user or visitor. The id makes the event unique, so a retry never counts it twice:

```go
simplestats.TrackCustomEvent(r, fmt.Sprint(order.ID), "order_shipped", simplestats.User(&user))
```

Attach custom properties to a user or visitor. Each name keeps one current value per person, values should be scalars:

```go
simplestats.TrackCustomProperties(r, map[string]any{"plan": "pro"}, simplestats.User(&user))

if visitor, ok := simplestats.CurrentVisitor(r); ok {
	simplestats.TrackCustomProperties(r, map[string]any{"newsletter": true}, visitor)
}
```

Properties of a visitor are inherited by a registration later in the same visit. Events and properties of a visitor that was never tracked (a bot, a blocked IP, an excluded path) are skipped.

Properties are sent as SimpleStats stores them: at most 50 per call (by name order), names and values cut to 252 characters, numbers, booleans, strings and text values such as `time.Time` only (nested maps, slices and structs are left out). An empty map sends nothing. Event names are cut to 255 characters.

### Properties Sent With the Registration

Return properties from a `TrackingProperties` method and they are sent with the user's registration:

```go
func (u *User) TrackingProperties(ctx context.Context) (map[string]any, error) {
	return map[string]any{"plan": u.Plan}, nil
}
```

### Properties Resolved for Every Visitor

A visitor properties resolver runs when a visitor is first tracked, for example to record an A/B test variant:

```go
simplestats.New(
	simplestats.TrackUsers[models.User](),
	simplestats.ResolveVisitorProperties(func(r *web.Request) (map[string]any, error) {
		variant := "A"
		if r.CookieValue("beta") != "" {
			variant = "B"
		}

		return map[string]any{"ab_test": variant}, nil
	}),
),
```

A failing or panicking resolver never breaks your app: the error is reported and the visitor or user is tracked without the properties. The same holds for every method of your user and payment models the package calls (`TrackingID`, `TrackingGross`, `PassesTrackingCondition`, ...): a panic is reported and the model is not tracked, your `model.Create` or `model.Save` still succeeds.

### Listening to Tracked Data

Right before a tracking request is queued, the package dispatches an event with the exact payload: `VisitorTracked`, `UserTracked`, `LoginTracked`, `PaymentTracked`, `CustomEventTracked` and `CustomPropertiesTracked`. Listen to them like to any other event:

```go
Listeners: []laravel.Listener{
	laravel.Listen(func(ctx context.Context, e simplestats.PaymentTracked) error {
		slog.InfoContext(ctx, "Payment sent to SimpleStats", "payload", e.Payload)

		return nil
	}),
},
```

A failing listener is reported and never stops the tracking.

## Configuration

Every option has a default and an environment variable, so most apps only set the API token. These are all options with their defaults:

```bash
# SimpleStats is enabled by default. Disabling it stops all tracking.
SIMPLESTATS_ENABLED=true

# Paths that are never tracked, comma-separated. `*` matches anything.
SIMPLESTATS_EXCEPT=telescope*,horizon*,pulse*,admin*

# Your app's own domain (the host of APP_URL) is never recorded as a referer. List further
# domains that belong to the same project, e.g. a marketing site on Webflow or Next.js
# (www.my-app.com). They are not recorded as referers either, and beacon requests from their
# pages are counted, while beacon requests from any other site are ignored.
SIMPLESTATS_OWN_DOMAINS=

# IP addresses or CIDR ranges (IPv4 and IPv6) that are never tracked, comma-separated,
# e.g. 192.168.1.1,10.0.0.0/8,172.16.0.0/12
SIMPLESTATS_BLOCKED_IPS=

# If you are not told to change the API URL, keep the default. The API token is required, you
# get one after creating your team and project on https://simplestats.io. Without a token
# nothing is sent.
SIMPLESTATS_API_URL=https://simplestats.io/api/v1/
SIMPLESTATS_API_TOKEN=

# The queue the tracking API calls are dispatched to, so they never block a request.
SIMPLESTATS_QUEUE=default

# Log API error responses (4xx, 5xx) on every failed attempt. Transient errors like connection
# timeouts are only logged on the final attempt.
SIMPLESTATS_LOG_ERRORS=false

# The middleware group(s) the tracking middleware is appended to:
# - web     : classic server-rendered apps (html/template views, Inertia)
# - api     : headless / SPA frontends that only ever hit your API
# - web,api : hybrid setups (e.g. server-rendered marketing pages + SPA dashboard)
SIMPLESTATS_MIDDLEWARE_GROUPS=web

# Where a visitor's attribution (UTMs, referer, entry page) is kept for the day.
# - session (default): in the visitor's session. Needs a session cookie and works in classic,
#   session-bound apps. Survives mobile IP changes because the cookie identifies the visitor.
# - cache: in your app's default cache store, keyed by a daily hash of IP + User-Agent. Works in
#   stateless / headless setups (token auth, SPA on a separate domain) without a session cookie.
#   Loses precision when the visitor's IP changes (mobile network switches), the same trade-off
#   privacy-first tools like Plausible and Fathom make.
# Requests without a session (the api group) are not tracked with `session`, so api-only setups
# need `cache`.
SIMPLESTATS_TRACKING_STORAGE=session

# Only needed for pages that never reach your app, see "Beacon" below.
SIMPLESTATS_BEACON_ENABLED=false
SIMPLESTATS_BEACON_PATH=assets/v

# Counts the pages each visitor opens, see "Page Views" below.
SIMPLESTATS_PAGE_VIEWS=true
```

An invalid value (such as `SIMPLESTATS_TRACKING_STORAGE=file` or an unknown middleware group) stops the app at startup with an error naming the setting. Setting a list from the environment replaces its default. To extend a list or change the tracking codes, pass `simplestats.Configure` to `simplestats.New`:

```go
simplestats.New(
	simplestats.TrackUsers[models.User](),
	simplestats.Configure(func(cfg *simplestats.Config) {
		cfg.Except = append(cfg.Except, "dashboard*", "settings*")
		cfg.OwnDomains = append(cfg.OwnDomains, "www.my-app.com")
	}),
),
```

Printing or logging the `Config` never shows the API token.

### Tracking Codes

The tracking codes and the query parameters read for each of them. The first non-empty parameter wins, and only the codes listed here are tracked:

| Code | Query parameters |
|------|------------------|
| `source` | `utm_source`, `ref` |
| `medium` | `utm_medium`, `adGroup`, `adGroupId` |
| `campaign` | `utm_campaign` |
| `term` | `utm_term` |
| `content` | `utm_content` |

Change them with `simplestats.Configure` through the `TrackingCodes` field (a `map[string][]string`):

```go
cfg.TrackingCodes["source"] = append(cfg.TrackingCodes["source"], "via")
```

The referer is no tracking code: it comes from the `Referer` header (or a forwarded `document_referer` query parameter / `X-Document-Referer` header for headless setups).

## Queue

All API calls run as queued jobs, so no request waits for the SimpleStats API, and failed calls are retried (15 tries over about a week; requests the API rejects with a 4xx other than 429 are dropped). Inside a request, everything tracked (the visitor, registrations, logins, payments, custom events) is pushed to the queue from a background goroutine once your handler returned, in the order it was tracked and always the visitor first; graceful shutdown waits for it. Outside a request (commands, queue jobs) it is pushed right away. Tracking called inside a database transaction waits for its commit and is dropped on rollback, the request's visitor is sent anyway. It never fails the transaction: errors of the queue push or of your listeners on the `...Tracked` events are reported instead. Keep a queue worker running, like for any other job of your app:

```bash
laravel queue:work
# or
go run . queue:work
```

On the `sync` queue connection the API calls of a request run in that background goroutine, after your handler returned, and page views stay off.

## Page Views

The package counts the pages each visitor opens, so you see how deep visitors from each channel, campaign and entry page browse, and which pages are viewed most. Page views are on by default and do not count against your monthly event quota.

Your app runs as one long-lived process, so each server process collects page views in memory and sends them as one batch per minute through your queue (and when the server shuts down, as long as the server's other background work finishes within `SERVER_SHUTDOWN_TIMEOUT`). They stay off while your default queue connection is `sync`, because every batch would then be sent inside a page request. To turn page views off, set `SIMPLESTATS_PAGE_VIEWS=false`.

Document requests, Inertia visits, Livewire `wire:navigate`, Turbo Drive and htmx boosted navigations count. Prefetches, partial reloads, JSON responses, downloads, error pages, paths in `except` and routes behind `auth.Authenticate`, `auth.RequireVerifiedEmail` or an `auth.Via` request guard (logged-in app usage) do not. A page forwarded with `X-Page` or `?page=` counts without its query and fragment.

## Status Check

Check your setup with the status command:

```bash
laravel simplestats:status
# or
go run . simplestats:status
```

It shows whether tracking is enabled, the API token is set, which queue is used, which bot detection is active, a reminder about trusted proxies, whether page views are on, and whether the API is reachable with your token (`--skip-api` skips that check). It exits with a non-zero code when something is broken (missing token, API not reachable, token rejected), so it also works as a health check.

## Beacon

Only needed for pages that never reach your app: pages served from a static cache or CDN ("Cache Everything"), a marketing site outside your app (Next.js, Webflow, Framer, ...) or a single page app on another domain that talks to your API.

Enabling the beacon (`SIMPLESTATS_BEACON_ENABLED=true`) registers a tiny GET endpoint that returns a 1x1 pixel, plus a script at the same path with `.js` appended that requests it on every page view. Add it to your layout or to your marketing site:

```html
<script src="https://my-app.com/assets/v.js" defer></script>
```

The route is registered in the first group of `SIMPLESTATS_MIDDLEWARE_GROUPS`, so it always carries the tracking middleware. Beacon requests are only counted from your own domains (`APP_URL` and `SIMPLESTATS_OWN_DOMAINS`). See [Static Caching & CDNs](https://simplestats.io/docs/static-caching) for details.

Pick a path that looks like a regular asset: paths containing "track", "stats", "analytics", "beacon", "collect" or "pixel" are blocked by common ad blocker lists, and a path with a file extension may be cached by your CDN before it ever reaches your app.

## Tracking Storage

A visitor is tracked once per day. Its attribution (UTMs, referer, entry page, visitor properties) is kept for the rest of the day, so a registration or payment later in the visit is linked to the channel it came from. By default it lives in the visitor's session. For stateless setups without a session cookie, set `SIMPLESTATS_TRACKING_STORAGE=cache` and `SIMPLESTATS_MIDDLEWARE_GROUPS=api` (or `web,api`). With `session` storage, requests without a session (every request in the `api` group) are not tracked at all, otherwise each of them would count as a new visitor. The cache storage, skip hints and the page view pause use your app's default cache store; use a shared store (database, redis) when web server and queue worker run as separate processes. `laravel simplestats:status` warns when the store is `memory`.

## Bot Detection

Bots and crawlers are filtered out before anything is tracked. Headless browsers, HTTP libraries (curl, python-requests, ...), browser prefetch requests and clients faking a real browser are skipped as well, and the SimpleStats API additionally filters datacenter IPs.

The package uses a small heuristic without any dependency. Bots are: an empty user agent or one longer than 1024 bytes, known bots by name (Googlebot, bingbot, ...), bot, crawler, monitoring and HTTP library tokens as whole words (curl, python-requests, okhttp, ...), and every other user agent that neither starts with `Mozilla/` or `Opera/` nor comes from a native app. Native apps count as visitors: iOS apps (`CFNetwork`) and Android apps (`Dalvik`). An app that sends its own user agent through an HTTP library (okhttp, Alamofire without `CFNetwork`) counts as a bot.

To use a detector of your own, such as a device detection library, pass `simplestats.DetectBots`. It replaces the heuristic and is only asked for requests that would be tracked otherwise:

```go
simplestats.New(
	simplestats.TrackUsers[models.User](),
	simplestats.DetectBots(func(userAgent string) bool {
		return detector.Parse(userAgent).IsBot()
	}),
),
```

Empty user agents and user agents longer than 1024 bytes always count as bots and never reach your detector.

## Removing the Middleware

The tracking middleware is the exported type `simplestats.Track`. To keep it off a group, remove it in `bootstrap/app.go`, which runs after every package:

```go
Middleware: func(m *laravel.Middleware, cfg *config.Config) {
	m.Remove(simplestats.Track{})
},
```

## Differences to the PHP Client

The package tracks the same data as [laravel-client](https://github.com/simplestats-io/laravel-client), with these differences:

- **Setup in code instead of a config file.** The user and payment models and the visitor resolver are registered in `simplestats.New(...)`. All other options are environment variables, including the lists (`SIMPLESTATS_EXCEPT`, `SIMPLESTATS_OWN_DOMAINS`, `SIMPLESTATS_BLOCKED_IPS`, `SIMPLESTATS_MIDDLEWARE_GROUPS`, `SIMPLESTATS_TRACKING_STORAGE`).
- **Optional methods instead of contracts.** There are no separate `...WithCondition` contracts: conditions are the optional `PassesTrackingCondition` and `WatchTrackingFields` methods. User properties come from an optional `TrackingProperties` method.
- **No payment provider adapters.** There is no Cashier for Laravel Go, so payments always go through `TrackablePayment`. A payment whose `TrackingPerson` fails is tracked without attribution instead of failing the save. Amounts are whole cents (`int64`).
- **Logins.** Laravel Go has no login event: session logins are detected by a middleware in the `web` group, token logins need `simplestats.TrackLogin(r, &user)`.
- **Sessionless requests.** With the `session` tracking storage, requests without a session (the `api` group) are not tracked. The PHP client counts each of them as a new visitor; use the `cache` storage for API-only setups.
- **Transactions.** Tracking inside a database transaction waits for the commit and never makes the transaction fail; a failing queue push or event listener is reported. A rollback drops the event, not the request's visitor.
- **Length limits.** Tracking codes, referer and entry page are cut to 255 characters before they are stored in the session or cache, properties to the 50 entries and 252 characters SimpleStats keeps. The PHP client sends them in full and the API cuts them.
- **Page views** are collected by each server process and sent once a minute, no queue worker buffer is involved. Only the `sync` driver turns them off. With several server processes, a visitor may get a few more views than the daily cap.
- **Bot detection** is a heuristic, with a hook for a detector of your own (see above). User agents longer than 1024 bytes always count as bots.
- **Days and times are UTC.** A visitor's day starts at midnight UTC.
- **Proxies.** `X-Forwarded-For` only counts through the trusted proxies of Laravel Go (see [Trust your reverse proxy](#trust-your-reverse-proxy)), the PHP client reads it from any request. `CF-Connecting-IP`, `True-Client-IP` and `X-Real-IP` work as in PHP (see the security note under [Trust your reverse proxy](#trust-your-reverse-proxy)).
- **Blocked IP ranges** also work for IPv6.
- **The status command** has no payments and no queue worker line.

## Privacy

The package runs on your server, not in your visitors' browser. It sets no cookies of its own (the `session` tracking storage uses the session your app already has), and IP addresses and user agents are only used to detect country and device, never stored. Visitors are counted with an anonymous hash of IP, user agent and your `APP_KEY` that changes every day. SimpleStats is GDPR compliant and hosted in the EU, see our [compliance page](https://simplestats.io/compliance).

## Documentation

- [SimpleStats documentation](https://simplestats.io/docs)
- [API reference on pkg.go.dev](https://pkg.go.dev/github.com/simplestats-io/laravel-go-client)

## Testing

```bash
go test -race ./...
```

## Changelog

Please see [CHANGELOG](CHANGELOG.md) for more information on what has changed recently.

## Security Vulnerabilities

Please review [our security policy](https://github.com/simplestats-io/laravel-go-client/security/policy) on how to report security vulnerabilities.

## Credits

- [Zacharias Creutznacher](https://github.com/sairahcaz)
- [All Contributors](https://github.com/simplestats-io/laravel-go-client/graphs/contributors)

## License

The MIT License (MIT). Please see [License File](LICENSE) for more information.
