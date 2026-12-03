// Package simplestats is the SimpleStats client for Laravel Go: server-side analytics of
// visitors, registrations, logins, payments and page views, sent to https://simplestats.io.
//
// Install it in bootstrap/app.go and name your user model:
//
//	Packages: []laravel.Package{
//		simplestats.New(
//			simplestats.TrackUsers[models.User](),
//		),
//	},
//
// Then set SIMPLESTATS_API_TOKEN in .env. See the README for payments, custom events, the
// beacon and every setting.
package simplestats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/web"

	"github.com/simplestats-io/laravel-go-client/internal/ip"
)

// Version is sent as X-SimpleStats-Client-Version with every API request.
const Version = "1.0.0"

// Client is the package. Install it with New in laravel.Options.Packages; its jobs, ticks and
// middleware reach it through From. Printing or logging it never shows the API token.
type Client struct {
	configure         []func(cfg *Config)
	optionErrors      []error
	users             *userTracking
	payments          []laravel.Listener
	visitorProperties func(r *web.Request) (map[string]any, error)
	botDetector       func(userAgent string) bool

	config       Config
	except       []*regexp.Regexp
	pageViews    *pageViewBuffer
	proxyWarning ip.Warning
}

// Option changes what the client tracks or how. Pass options to New.
type Option func(c *Client)

// New returns the package, ready to be listed in laravel.Options.Packages.
func New(options ...Option) *Client {
	c := &Client{}
	for _, option := range options {
		option(c)
	}

	return c
}

// Configure changes the settings after they were read from the environment, such as adding an
// own domain or a tracking code parameter.
func Configure(change func(cfg *Config)) Option {
	return func(c *Client) {
		c.configure = append(c.configure, change)
	}
}

// ResolveVisitorProperties resolves custom properties for a visitor at the moment it is first
// tracked, such as an A/B test variant from a cookie. They are sent with the visitor and
// inherited by a registration later in the same visit. An error is reported and the visitor is
// tracked without properties.
func ResolveVisitorProperties(resolve func(r *web.Request) (map[string]any, error)) Option {
	return func(c *Client) {
		c.visitorProperties = resolve
	}
}

// DetectBots replaces the built-in bot heuristic with your own detector, such as a device
// detection library. It is called last, only for requests that would be tracked otherwise, and
// reports whether the user agent is a bot. Empty user agents and user agents longer than 1024
// bytes always count as bots and never reach it.
func DetectBots(isBot func(userAgent string) bool) Option {
	return func(c *Client) {
		c.botDetector = isBot
	}
}

// From returns the client installed in ctx's application. It panics when the application does
// not list the package in its options.
func From(ctx context.Context) *Client {
	return laravel.ServicesOf[*Client](ctx)
}

// lookup is From for code that must never break the host app: tracking functions called
// without the package installed, or with a context that carries no application, do nothing.
func lookup(ctx context.Context) (client *Client, ok bool) {
	defer func() {
		if recover() != nil {
			client, ok = nil, false
		}
	}()

	if ctx == nil {
		return nil, false
	}

	return From(ctx), true
}

// String prints the client's settings with the API token redacted.
func (c *Client) String() string {
	return "simplestats.Client" + c.config.String()
}

// GoString is String, for %#v.
func (c *Client) GoString() string {
	return c.String()
}

// LogValue logs the client's settings with the API token redacted.
func (c *Client) LogValue() slog.Value {
	return c.config.LogValue()
}

// Config returns the settings the client registered with.
func (c *Client) Config() Config {
	return c.config
}

// Register installs the package in an application. Laravel may call it more than once, so it
// sets everything up from scratch every time.
func (c *Client) Register(app *laravel.Registrar) error {
	if err := errors.Join(c.optionErrors...); err != nil {
		return err
	}

	cfg := configFromEnv(app.Env())
	for _, change := range c.configure {
		change(&cfg)
	}
	if err := cfg.validate(); err != nil {
		return err
	}

	c.config = cfg
	c.except = compilePatterns(cfg.Except)
	c.pageViews = newPageViewBuffer()

	app.Services(c)
	app.Commands(&statusCommand{})
	// Registered while disabled too, so jobs that were queued before keep running.
	app.Jobs(sendAPIRequest{}, sendPageViews{})

	if !cfg.Enabled {
		return nil
	}

	c.registerMiddleware(app)
	c.registerBeacon(app)
	c.registerPageViews(app)

	if c.users != nil {
		app.Listeners(c.users.listeners...)
	}
	app.Listeners(c.payments...)

	return nil
}

func (c *Client) registerMiddleware(app *laravel.Registrar) {
	groups := c.config.groups()

	app.Middleware(func(m *laravel.Middleware) {
		for _, group := range groups {
			switch group {
			case "web":
				m.Web.Append(Track{})
			case "api":
				m.API.Append(Track{})
			}
		}

		// Appended to web whatever the groups say, so session logins are seen wherever the
		// session lives. After Track, so Track sends a login after its visitor.
		m.Web.Append(SessionLogins{})
	})

	for _, group := range groups {
		if group == "api" && c.config.TrackingStorage == SessionStorage {
			slog.Warn("[simplestats] SIMPLESTATS_MIDDLEWARE_GROUPS includes api but the tracking storage is session. API requests have no session, so the tracking middleware skips them. Set SIMPLESTATS_TRACKING_STORAGE=cache for headless and SPA setups.")
		}
	}

	if c.config.Beacon.Enabled && c.config.beaconPath() == "" {
		slog.Warn("[simplestats] SIMPLESTATS_BEACON_ENABLED is true but SIMPLESTATS_BEACON_PATH is empty, so no beacon route was registered. Set a path like assets/v.")
	}
}

// compilePatterns turns Laravel's Str::is patterns (* matches anything) into anchored regular
// expressions.
func compilePatterns(patterns []string) []*regexp.Regexp {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		if pattern != "/" {
			pattern = strings.Trim(pattern, "/")
		}

		quoted := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, `.*`)
		compiled = append(compiled, regexp.MustCompile(`^(?s)`+quoted+`\z`))
	}

	return compiled
}

// excluded reports whether a path (as Laravel's Request::is compares it: decoded, without
// outer slashes, / for the root) matches an except pattern.
func (c *Client) excluded(path string) bool {
	for _, pattern := range c.except {
		if pattern.MatchString(path) {
			return true
		}
	}

	return false
}

// matchPath is a path the way Laravel's Request::is compares it.
func matchPath(path string) string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return "/"
	}

	return percentDecode(trimmed)
}

// percentDecode is PHP's rawurldecode: invalid escapes stay as they are.
func percentDecode(value string) string {
	if !strings.Contains(value, "%") {
		return value
	}

	decoded := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		if value[i] == '%' && i+2 < len(value) && isHex(value[i+1]) && isHex(value[i+2]) {
			decoded = append(decoded, unhex(value[i+1])<<4|unhex(value[i+2]))
			i += 2

			continue
		}
		decoded = append(decoded, value[i])
	}

	return strings.ToValidUTF8(string(decoded), "�")
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// timeFormat is the payload's time format, validated literally by the API
// (date_format:Y-m-d H:i:s P).
const timeFormat = "2006-01-02 15:04:05 -07:00"

// FormatTime formats a time as the API expects it: UTC in Y-m-d H:i:s P, such as
// 2026-12-01 19:30:00 +00:00.
func FormatTime(t time.Time) string {
	return t.UTC().Format(timeFormat)
}

// safely runs fn, which calls methods of the application's models, and reports a panic instead
// of passing it on: tracking must never break the application's write.
func safely(ctx context.Context, fn func()) {
	defer func() {
		if recovered := recover(); recovered != nil {
			report(ctx, &panicError{value: recovered})
		}
	}()

	fn()
}

func report(ctx context.Context, err error) {
	if err == nil {
		return
	}

	defer func() { _ = recover() }()
	laravel.Report(ctx, fmt.Errorf("simplestats: %w", err))
}
