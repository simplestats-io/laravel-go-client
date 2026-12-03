package simplestats

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/queue"
	"go.laravel.com/str"
)

// statusCommand is simplestats:status, as laravel-client's StatusCommand: it shows whether the
// client is set up correctly and exits with status 1 when something is broken.
type statusCommand struct {
	skipAPI bool
}

func (*statusCommand) Name() string { return "simplestats:status" }

func (*statusCommand) Description() string {
	return "Show whether the SimpleStats client is set up correctly, including page views"
}

func (s *statusCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&s.skipAPI, "skip-api", false, "Do not check the API connection")
}

type style int

const (
	plain style = iota
	info
	comment
	failure
)

type statusReport struct {
	console *console.Console
	errors  int
}

func (r *statusReport) detail(label, value string, s style) {
	dots := strings.Repeat(".", max(28-utf8.RuneCountInString(label), 2))
	value = console.Escape(value)

	switch s {
	case info:
		value = "<fg=green>" + value + "</>"
	case comment:
		value = "<fg=yellow>" + value + "</>"
	case failure:
		value = "<fg=red>" + value + "</>"
	}

	r.console.Markup("  " + console.Escape(label) + " <fg=gray>" + dots + "</> " + value)
}

func (r *statusReport) fail(label, value string) {
	r.errors++
	r.detail(label, value, failure)
}

func (s *statusCommand) Run(ctx context.Context, c *console.Console) error {
	client := From(ctx)
	cfg := client.config
	appConfig := config.From(ctx)
	report := &statusReport{console: c}

	c.NewLine()

	if !cfg.Enabled {
		report.detail("Tracking", "disabled (SIMPLESTATS_ENABLED=false)", comment)
		c.NewLine()

		return nil
	}

	report.detail("Tracking", "enabled", info)

	if cfg.APIToken == "" {
		report.fail("API token", "missing, set SIMPLESTATS_API_TOKEN")
	} else {
		report.detail("API token", "set", info)
	}

	connection, driver := queueConnection(appConfig)
	report.detail("Queue connection", fmt.Sprintf("%s (driver %q, queue %q)", cmp.Or(connection, "none"), cmp.Or(driver, "unknown"), cfg.Queue), plain)
	cacheStore(report, appConfig.Cache.Store, driver)

	if client.botDetector != nil {
		report.detail("Bot detection", "your own detector (DetectBots)", info)
	} else {
		report.detail("Bot detection", "built-in heuristic, pass simplestats.DetectBots to use your own detector (see README)", info)
	}

	// The trusted proxies live in the HTTP kernel, which a command cannot see, so this is a hint
	// unless the app runs on Laravel Cloud (where Laravel trusts every proxy by default).
	if appConfig.App.Cloud {
		report.detail("Trusted proxies", "Laravel Cloud, every proxy is trusted unless the app lists its own", info)
	} else {
		report.detail("Trusted proxies", "behind a reverse proxy or load balancer, list it in m.Proxies in bootstrap/app.go, otherwise every visitor gets the proxy's IP (see README)", plain)
	}

	s.pageViews(ctx, report, client, appConfig)

	if !s.skipAPI && cfg.APIToken != "" {
		checkAPI(ctx, report, client)
	}

	c.NewLine()

	if report.errors > 0 {
		return &console.ExitError{Code: 1}
	}

	return nil
}

// cacheStore: the queue worker writes skip hints and the page view pause into the cache for the
// server to read, which a store that lives inside one process never passes on.
func cacheStore(report *statusReport, store, queueDriver string) {
	if (store == "memory" || store == "discard") && queueDriver != "sync" {
		report.detail("Cache store", fmt.Sprintf("%s, use a shared store (database, redis) so the queue worker's skip hints and page view pause reach the server (CACHE_STORE)", store), comment)

		return
	}

	report.detail("Cache store", store, plain)
}

func (s *statusCommand) pageViews(ctx context.Context, report *statusReport, client *Client, appConfig *config.Config) {
	connection, driver := queueConnection(appConfig)

	switch client.pageViewsStatus(appConfig) {
	case pageViewsDisabled:
		report.detail("Page views", "disabled (SIMPLESTATS_PAGE_VIEWS=false)", comment)

		return
	case pageViewsOnSyncQueue:
		report.detail("Page views", fmt.Sprintf("off, the %q queue would send every view inside the web request. Use a real queue to count them", driver), comment)

		return
	}

	report.detail("Page views", "enabled", info)
	report.detail("Sending", "collected by each server process, sent once a minute through the queue", info)

	if sizes, ok, err := queue.From(ctx).Sizes(ctx, connection, client.config.Queue); err == nil && ok {
		report.detail("Pending jobs", fmt.Sprint(sizes.Total()), plain)
	} else {
		report.detail("Pending jobs", "unknown (queue size not available)", plain)
	}

	if until, found, err := cache.Get[int64](ctx, pauseCacheKey); err == nil && found {
		if left := until - date.Now(ctx).Unix(); left > 0 {
			report.detail("Paused", fmt.Sprintf("for %d s, the monthly event limit is reached", left), comment)
		}
	}
}

// checkAPI sends an empty batch, which validation rejects (422) after authentication and the
// event limit check, so it tests token and endpoint without booking anything.
func checkAPI(ctx context.Context, report *statusReport, client *Client) {
	res, err := client.post(ctx, endpointViews, map[string]any{"batch_id": str.UUID(), "views": []any{}})
	if err != nil {
		report.fail("API", "not reachable at "+client.config.APIURL)

		return
	}

	paused := false
	if res.Successful() {
		var body map[string]any
		if json.Unmarshal(res.Body, &body) == nil && body["pause"] != nil {
			paused = true
		}
	}

	switch {
	case res.Status == 422:
		report.detail("API", "reachable, token valid", info)
	case paused:
		report.detail("API", "reachable, monthly event limit reached", comment)
	case res.Status == 429:
		report.detail("API", "reachable, rate limited right now", comment)
	case res.Status == 401 || res.Status == 403:
		report.fail("API", fmt.Sprintf("token rejected (HTTP %d)", res.Status))
	case res.Status == 404:
		report.fail("API", "page views endpoint not found, the SimpleStats server may be outdated")
	default:
		report.fail("API", fmt.Sprintf("unexpected response (HTTP %d)", res.Status))
	}
}
