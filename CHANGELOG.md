# Changelog

All notable changes to `github.com/simplestats-io/laravel-go-client` will be documented in this file.

## v1.1.0 - 2026-12-04

### Upgrade notes

This release requires Laravel for Go 0.2. Run `go get go.laravel.com@v0.2.0` and apply the upgrade guide bundled with `go.laravel.com` (`docs/upgrade.md`). Applications that stay on Laravel for Go 0.1 keep using version 1.0 of this package.

### Changed

- Support Laravel for Go 0.2

**Full Changelog**: https://github.com/simplestats-io/laravel-go-client/compare/v1.0.1...v1.1.0

## v1.0.1 - 2026-12-03

### Fixed

- Page view pings (`X-Page` header or `?page=`) sent from a route behind the auth middleware are no longer counted, the same as a regular request to such a route.
- Large page view buffers are split into batches of at most 1000 entries and 48 KB, each with its own batch id, so the API no longer rejects an oversized batch.
- A login is now recognized for user models with a `TrackingID`: the session user is compared with the model's primary key, not with its tracking id.
- The visitor hash is built from the raw `User-Agent` header, so a user agent with bytes outside UTF-8 gives the same hash as the PHP client.
- `laravel simplestats:status` warns when the cache store is `memory` or `discard` while the queue is not `sync`: the page view pause and the cache tracking storage would not reach the queue worker.

Update with `go get github.com/simplestats-io/laravel-go-client@v1.0.1`.

## v1.0.0 - 2026-12-03

The first release of the official SimpleStats client for [Laravel Go](https://laravel.com/go). It tracks the same data as the PHP client and sends it to the same dashboard. Setup and every option are explained in the [README](https://github.com/simplestats-io/laravel-go-client#readme).

### Added

- **Visitors:** tracked once per day with UTM parameters, referrer, entry page, country and device, kept in the session or (for headless and SPA setups) in the cache.
- **Registrations and logins:** `simplestats.TrackUsers[models.User]()` tracks every created user, no methods needed on the model (key and `CreatedAt` are read as they are, optional `TrackingID`, `TrackingTime`, `PassesTrackingCondition` / `WatchTrackingFields` and `TrackingProperties`). Session logins are detected by a middleware, token logins are one call: `simplestats.TrackLogin(r, &user)`.
- **Payments:** `simplestats.TrackPayments[models.Payment]()` with the `TrackablePayment` interface (amounts in cents as `int64`), one-time and recurring (MRR / ARR via `TrackingSubscription`), attributed to a user or a guest checkout visitor. Works with any payment provider.
- **Page views:** collected by the server process and sent as one batch per minute through your queue, with views per visitor, bounce rate and top pages. Routes behind a login are left out.
- **Custom events and properties:** `simplestats.TrackCustomEvent` and `simplestats.TrackCustomProperties` for users and visitors, plus visitor properties through `simplestats.ResolveVisitorProperties`.
- **Beacon:** an optional pixel endpoint and script for pages that never reach your app (static caches, CDNs, marketing sites).
- **`simplestats:status`:** checks token, queue, page views and API reachability, and exits non-zero when something is broken.
- **Bot detection hook:** a built-in heuristic filters bots, `simplestats.DetectBots` plugs in a detector of your own.

### Requirements

- Laravel Go 0.1 (beta)
- Go 1.27 or later
- A queue worker (`laravel queue:work`), page views stay off on the `sync` queue

Install it with `go get github.com/simplestats-io/laravel-go-client@v1.0.0`.
