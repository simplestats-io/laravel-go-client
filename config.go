package simplestats

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"go.laravel.com/config"

	"github.com/simplestats-io/laravel-go-client/internal/rules"
)

// TrackingStorage is where a visitor's attribution (UTMs, referer, entry page) is kept for the
// day.
type TrackingStorage string

const (
	// SessionStorage keeps it in the visitor's session. It survives IP changes and needs a
	// session cookie. Requests without a session (the api group) are not tracked.
	SessionStorage TrackingStorage = "session"
	// CacheStorage keeps it in the application's default cache store, keyed by a daily hash of
	// IP and user agent. It works without a session (headless setups, SPAs on another domain)
	// and loses the visitor when its IP changes.
	CacheStorage TrackingStorage = "cache"
)

// Config holds the client's settings. Register reads every field from the environment
// (SIMPLESTATS_*), then applies the changes passed to New with Configure.
type Config struct {
	// Enabled turns all tracking on or off. SIMPLESTATS_ENABLED, default true.
	Enabled bool
	// Except lists paths that are never tracked, * matches anything (admin*).
	// SIMPLESTATS_EXCEPT, default telescope*, horizon*, pulse*, admin*.
	Except []string
	// OwnDomains lists further domains of the same project (www.my-app.com). Like the host of
	// APP_URL they are never recorded as referers, and beacon requests from their pages count.
	// SIMPLESTATS_OWN_DOMAINS.
	OwnDomains []string
	// BlockedIPs lists IP addresses or CIDR ranges (IPv4 and IPv6) that are never tracked.
	// SIMPLESTATS_BLOCKED_IPS.
	BlockedIPs []string
	// APIURL is the base URL of the SimpleStats API. SIMPLESTATS_API_URL, default
	// https://simplestats.io/api/v1/.
	APIURL string
	// APIToken is the project's API token from https://simplestats.io. Without one nothing is
	// sent. SIMPLESTATS_API_TOKEN.
	APIToken string
	// Queue is the queue the API calls are dispatched to. SIMPLESTATS_QUEUE, default "default".
	Queue string
	// LogErrors logs API error responses on every failed attempt. Transient errors such as
	// connection timeouts are only logged on the final attempt. SIMPLESTATS_LOG_ERRORS.
	LogErrors bool
	// MiddlewareGroups are the middleware groups the tracking middleware is appended to: web,
	// api or both. SIMPLESTATS_MIDDLEWARE_GROUPS, default web.
	MiddlewareGroups []string
	// TrackingStorage is where a visitor's attribution is kept. SIMPLESTATS_TRACKING_STORAGE,
	// default session.
	TrackingStorage TrackingStorage
	// Beacon is the pixel endpoint for pages that never reach the app.
	Beacon BeaconConfig
	// PageViews counts the pages each visitor opens.
	PageViews PageViewsConfig
	// TrackingCodes maps each tracking code (source, medium, campaign, term, content) to the
	// query parameters read for it. The first non-empty parameter wins, and only the codes
	// listed here are tracked.
	TrackingCodes map[string][]string
}

// BeaconConfig configures the beacon: a 1x1 pixel plus a script at the same path with .js
// appended that requests it on every page view.
type BeaconConfig struct {
	// Enabled registers the beacon routes. SIMPLESTATS_BEACON_ENABLED, default false.
	Enabled bool
	// Path is the pixel's path. Pick one that looks like a regular asset: ad blockers block
	// paths containing "track", "stats", "analytics", "beacon", "collect" or "pixel".
	// SIMPLESTATS_BEACON_PATH, default assets/v.
	Path string
}

// PageViewsConfig configures page views. They go through the queue and stay off while the
// default queue connection is sync.
type PageViewsConfig struct {
	// Enabled counts page views. SIMPLESTATS_PAGE_VIEWS, default true.
	Enabled bool
}

// DefaultConfig returns the settings used when no environment variable is set.
func DefaultConfig() Config {
	return Config{
		Enabled:          true,
		Except:           []string{"telescope*", "horizon*", "pulse*", "admin*"},
		APIURL:           "https://simplestats.io/api/v1/",
		Queue:            "default",
		MiddlewareGroups: []string{"web"},
		TrackingStorage:  SessionStorage,
		Beacon:           BeaconConfig{Path: "assets/v"},
		PageViews:        PageViewsConfig{Enabled: true},
		TrackingCodes:    rules.DefaultTrackingCodes(),
	}
}

func configFromEnv(env *config.Env) Config {
	cfg := DefaultConfig()

	cfg.Enabled = env.Bool("SIMPLESTATS_ENABLED", cfg.Enabled)
	cfg.Except = envList(env, "SIMPLESTATS_EXCEPT", cfg.Except)
	cfg.OwnDomains = envList(env, "SIMPLESTATS_OWN_DOMAINS", cfg.OwnDomains)
	cfg.BlockedIPs = envList(env, "SIMPLESTATS_BLOCKED_IPS", cfg.BlockedIPs)
	cfg.APIURL = env.String("SIMPLESTATS_API_URL", cfg.APIURL)
	cfg.APIToken = env.String("SIMPLESTATS_API_TOKEN", cfg.APIToken)
	cfg.Queue = env.String("SIMPLESTATS_QUEUE", cfg.Queue)
	cfg.LogErrors = env.Bool("SIMPLESTATS_LOG_ERRORS", cfg.LogErrors)
	cfg.MiddlewareGroups = envList(env, "SIMPLESTATS_MIDDLEWARE_GROUPS", cfg.MiddlewareGroups)
	cfg.TrackingStorage = env.Value("SIMPLESTATS_TRACKING_STORAGE", cfg.TrackingStorage, parseTrackingStorage)
	cfg.Beacon.Enabled = env.Bool("SIMPLESTATS_BEACON_ENABLED", cfg.Beacon.Enabled)
	cfg.Beacon.Path = env.String("SIMPLESTATS_BEACON_PATH", cfg.Beacon.Path)
	cfg.PageViews.Enabled = env.Bool("SIMPLESTATS_PAGE_VIEWS", cfg.PageViews.Enabled)

	return cfg
}

// envList replaces the fallback only when the variable holds at least one entry.
func envList(env *config.Env, name string, fallback []string) []string {
	if list := env.List(name); len(list) > 0 {
		return list
	}

	return fallback
}

func parseTrackingStorage(value string) (TrackingStorage, error) {
	switch storage := TrackingStorage(strings.ToLower(strings.TrimSpace(value))); storage {
	case SessionStorage, CacheStorage:
		return storage, nil
	}

	return "", errors.New("isn't a tracking storage: use session or cache")
}

func (cfg *Config) validate() error {
	if _, err := parseTrackingStorage(string(cfg.TrackingStorage)); err != nil {
		return fmt.Errorf("simplestats: the tracking storage %q %w", cfg.TrackingStorage, err)
	}

	for _, group := range cfg.MiddlewareGroups {
		if group != "web" && group != "api" {
			return fmt.Errorf("simplestats: unknown middleware group %q in SIMPLESTATS_MIDDLEWARE_GROUPS, only web and api exist", group)
		}
	}

	return nil
}

// groups returns the middleware groups without duplicates, so the middleware is never appended
// twice to a group (every visitor would be tracked twice).
func (cfg *Config) groups() []string {
	var unique []string
	for _, group := range cfg.MiddlewareGroups {
		if !slices.Contains(unique, group) {
			unique = append(unique, group)
		}
	}

	return unique
}

func (cfg *Config) beaconPath() string {
	return strings.Trim(cfg.Beacon.Path, "/")
}

func (cfg Config) redacted() map[string]any {
	token := ""
	if cfg.APIToken != "" {
		token = "[redacted]"
	}

	return map[string]any{
		"Enabled":          cfg.Enabled,
		"Except":           cfg.Except,
		"OwnDomains":       cfg.OwnDomains,
		"BlockedIPs":       cfg.BlockedIPs,
		"APIURL":           cfg.APIURL,
		"APIToken":         token,
		"Queue":            cfg.Queue,
		"LogErrors":        cfg.LogErrors,
		"MiddlewareGroups": cfg.MiddlewareGroups,
		"TrackingStorage":  cfg.TrackingStorage,
		"Beacon":           cfg.Beacon,
		"PageViews":        cfg.PageViews,
		"TrackingCodes":    cfg.TrackingCodes,
	}
}

var configFields = []string{
	"Enabled", "Except", "OwnDomains", "BlockedIPs", "APIURL", "APIToken", "Queue", "LogErrors",
	"MiddlewareGroups", "TrackingStorage", "Beacon", "PageViews", "TrackingCodes",
}

// String prints the settings with the API token redacted, so a logged or printed config never
// leaks it.
func (cfg Config) String() string {
	values := cfg.redacted()
	parts := make([]string, 0, len(configFields))
	for _, field := range configFields {
		parts = append(parts, fmt.Sprintf("%s:%v", field, values[field]))
	}

	return "{" + strings.Join(parts, " ") + "}"
}

// GoString is String for the %#v verb.
func (cfg Config) GoString() string {
	return "simplestats.Config" + cfg.String()
}

// LogValue logs the settings with the API token redacted.
func (cfg Config) LogValue() slog.Value {
	values := cfg.redacted()
	attrs := make([]slog.Attr, 0, len(configFields))
	for _, field := range configFields {
		attrs = append(attrs, slog.Any(field, values[field]))
	}

	return slog.GroupValue(attrs...)
}
