package simplestats_test

import (
	"testing"

	"go.laravel.com/httpclienttest"
)

func TestTheStatusCommandReportsAWorkingSetup(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "database"}))
	api := httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(422))

	client.Command("simplestats:status").
		AssertSuccessful().
		AssertOutputContains("API token").
		AssertOutputContains(`database (driver "database", queue "default")`).
		AssertOutputContains("Page views").
		AssertOutputContains("enabled").
		AssertOutputContains("built-in heuristic").
		AssertOutputContains("reachable, token valid").
		AssertOutputContains("Trusted proxies").
		AssertOutputContains("m.Proxies in bootstrap/app.go")

	api.AssertSent(func(req *httpclienttest.Request) bool {
		data := req.Data()
		views, _ := data["views"].([]any)
		id, _ := data["batch_id"].(string)

		return req.URL == "https://simplestats.test/api/v1/stats-views" && views != nil && len(views) == 0 && len(id) == 36
	})
}

func TestTheStatusCommandFailsWhenTheTokenIsRejectedOrTheAPIIsUnreachable(t *testing.T) {
	client := newApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(401))
	client.Command("simplestats:status").AssertFailed().AssertOutputContains("token rejected (HTTP 401)")

	client = newApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.FailedConnection())
	client.Command("simplestats:status").AssertFailed().AssertOutputContains("not reachable at https://simplestats.test/api/v1/")
}

func TestTheStatusCommandReportsTheMonthlyLimit(t *testing.T) {
	client := newApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{"pause": 3600}))

	client.Command("simplestats:status").AssertSuccessful().AssertOutputContains("monthly event limit reached")
}

func TestTheStatusCommandSkipsTheAPICheckOnRequest(t *testing.T) {
	client := newApp(t)
	api := httpclienttest.New(client)

	client.Command("simplestats:status --skip-api").AssertSuccessful()

	api.AssertNothingSent()
}

func TestTheStatusCommandExplainsWhyPageViewsAreOffOnTheSyncQueue(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "sync"}))
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(422))

	client.Command("simplestats:status").
		AssertSuccessful().
		AssertOutputContains(`off, the "sync" queue would send every view inside the web request`)
}

func TestTheStatusCommandFailsWithoutAToken(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"SIMPLESTATS_API_TOKEN": ""}))
	api := httpclienttest.New(client)

	client.Command("simplestats:status").AssertFailed().AssertOutputContains("missing, set SIMPLESTATS_API_TOKEN")

	api.AssertNothingSent()
}

func TestTheStatusCommandWorksWhileTrackingIsDisabled(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"SIMPLESTATS_ENABLED": "false"}))

	client.Command("simplestats:status").AssertSuccessful().AssertOutputContains("disabled (SIMPLESTATS_ENABLED=false)")
}

func TestTheStatusCommandWarnsAboutAProcessLocalCacheStore(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "database", "CACHE_STORE": "memory"}))

	client.Command("simplestats:status --skip-api").AssertSuccessful().AssertOutputContains("memory, use a shared store")

	client = newApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "database", "CACHE_STORE": "database"}))

	client.Command("simplestats:status --skip-api").AssertSuccessful().AssertOutputMissing("use a shared store")
}
