package simplestats_test

import (
	"strings"
	"testing"

	"go.laravel.com/laraveltest"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func beaconRoutes(route *routing.Router) {
	route.Get("/api/me", func(*web.Request) *web.Response { return web.JSON(map[string]any{"user": nil}) })
	route.Get("/test", text("<html>"))
}

func beaconApp(t testing.TB, storage string, setups ...setup) *laraveltest.Client {
	t.Helper()

	setups = append([]setup{
		withRoutes(beaconRoutes),
		withEnv(map[string]string{
			"SIMPLESTATS_TRACKING_STORAGE": storage,
			"SIMPLESTATS_BEACON_ENABLED":   "true",
			"SIMPLESTATS_BEACON_PATH":      "/assets/v/",
			"SIMPLESTATS_OWN_DOMAINS":      "marketing.test,spa.test",
			"APP_URL":                      "http://localhost",
		}),
	}, setups...)

	return newApp(t, setups...)
}

func ping(client *laraveltest.Client, headers ...string) *laraveltest.Client {
	c := client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "no-cors")
	for i := 0; i < len(headers); i += 2 {
		c = c.WithHeader(headers[i], headers[i+1])
	}

	return c
}

func TestTheBeaconIsNotRegisteredWhenDisabled(t *testing.T) {
	client := newApp(t, withRoutes(beaconRoutes))

	client.Get("/assets/v").AssertNotFound()
	client.Get("/assets/v.js").AssertNotFound()
}

func TestThePixelIsUncacheable(t *testing.T) {
	client := beaconApp(t, "cache")

	res := ping(client).Get("/assets/v").AssertOK().AssertHeader("Content-Type", "image/gif").AssertHeaderContains("Cache-Control", "no-store")
	if !strings.HasPrefix(res.Body, "GIF89a") {
		t.Fatalf("got %q", res.Body)
	}
}

func TestTheScriptIsCacheableAndNeverCountsAsAVisit(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	res := ping(client, "Host", "evil.test").Get("/assets/v.js").AssertOK().
		AssertHeaderContains("Content-Type", "application/javascript").
		AssertHeaderContains("Cache-Control", "public")
	if !strings.Contains(res.Body, `"http://localhost/assets/v"`) || strings.Contains(res.Body, "evil.test") {
		t.Fatalf("got %s", res.Body)
	}

	queued.AssertNothingPushed()
}

func TestTheEntryPageAndTrackingCodesComeFromTheReferer(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/pricing?utm_source=newsletter&utm_medium=email&utm_campaign=spring&utm_term=seo&utm_content=hero").
		Get("/assets/v").AssertOK()

	payload := onlyVisitor(t, queued)
	for key, want := range map[string]string{
		"page_entry": "/pricing", "track_source": "newsletter", "track_medium": "email",
		"track_campaign": "spring", "track_term": "seo", "track_content": "hero",
	} {
		if payload[key] != want {
			t.Errorf("%s: got %v, want %s", key, payload[key], want)
		}
	}
}

func TestExplicitParamsWinOverTheReferer(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/pricing?utm_source=newsletter").
		Get("/assets/v?page=/landing&utm_source=twitter&document_referer=https%3A%2F%2Fnews.test%2Farticle").AssertOK()

	payload := onlyVisitor(t, queued)
	if payload["page_entry"] != "/landing" || payload["track_source"] != "twitter" || payload["track_referer"] != "news.test" {
		t.Fatalf("got %v", payload)
	}
}

func TestArrayValuesInjectedThroughTheRefererAreIgnored(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/pricing?utm_source[]=array").Get("/assets/v").AssertOK()

	if got := onlyVisitor(t, queued)["track_source"]; got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestTheBeaconPathIsNeverAnEntryPage(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client).Get("/assets/v").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestABeaconVisitorIsTrackedOnce(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/first").Get("/assets/v")
	ping(client, "Referer", "http://localhost/second").Get("/assets/v")

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/first" {
		t.Fatalf("got %v", got)
	}
}

func TestBotsHotlinksAndExceptPagesAreDropped(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	client.WithIP("8.8.8.8").WithHeader("User-Agent", "Googlebot/2.1 (+http://www.google.com/bot.html)").
		WithHeader("Referer", "http://localhost/blog").Get("/assets/v").AssertOK()
	ping(client, "Referer", "https://hotlink.test/stolen?utm_source=spam").Get("/assets/v").AssertOK()
	ping(client, "Referer", "https://docs.marketing.test/").Get("/assets/v").AssertOK()
	ping(client, "Referer", "https://app.www.marketing.test/").Get("/assets/v").AssertOK()
	ping(client, "Sec-Fetch-Site", "cross-site").Get("/assets/v?page=/pricing").AssertOK()
	ping(client, "Referer", "https://marketing.test/").Get("/assets/v?page=/admin/settings").AssertOK()
	ping(client, "Referer", "http://localhost/admin/reports").Get("/assets/v").AssertOK()

	queued.AssertNothingPushed()
}

func TestSameSiteBeaconsWithoutARefererCount(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Sec-Fetch-Site", "same-site").Get("/assets/v?page=/pricing").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/pricing" {
		t.Fatalf("got %v", got)
	}
}

func TestCrossSiteBeaconsOfOwnDomainsAreTrackedWithCacheStorage(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Referer", "https://marketing.test/", "Sec-Fetch-Site", "cross-site").
		Get("/assets/v?page=/pricing&document_referer=https%3A%2F%2Fwww.marketing.test%2Fpricing").AssertOK()

	payload := onlyVisitor(t, queued)
	if payload["page_entry"] != "/pricing" || payload["track_referer"] != nil {
		t.Fatalf("got %v", payload)
	}
}

func TestCookielessCrossSiteBeaconsAreDroppedWithSessionStorage(t *testing.T) {
	client := beaconApp(t, "session")
	queued := queuetest.New(client)

	ping(client, "Referer", "https://marketing.test/", "Sec-Fetch-Site", "cross-site").Get("/assets/v?page=/pricing").AssertOK()

	queued.AssertNothingPushed()
}

func TestTheBeaconStartsTheVisitWhenAnAPICallArrivesFirst(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty").Get("/api/me").AssertOK()
	ping(client, "Referer", "https://spa.test/", "Sec-Fetch-Dest", "empty").Get("/assets/v?page=/landing&utm_source=newsletter").AssertOK()

	payload := onlyVisitor(t, queued)
	if payload["page_entry"] != "/landing" || payload["track_source"] != "newsletter" {
		t.Fatalf("got %v", payload)
	}
}

func TestABackgroundRequestThatForwardsThePageStartsTheVisit(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty", "X-Page", "/landing").Get("/api/me?utm_source=newsletter").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/landing" {
		t.Fatalf("got %v", got)
	}
}

func TestABackgroundRequestStartsTheVisitWhenTheBeaconIsDisabled(t *testing.T) {
	client := newApp(t, withRoutes(beaconRoutes), withEnv(map[string]string{"SIMPLESTATS_TRACKING_STORAGE": "cache"}))
	queued := queuetest.New(client)

	ping(client, "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty").Get("/api/me").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/api/me" {
		t.Fatalf("got %v", got)
	}
}

func TestPageLoadsStartTheVisitWhenTheBeaconIsEnabled(t *testing.T) {
	client := beaconApp(t, "cache")
	queued := queuetest.New(client)

	ping(client, "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document").Get("/test").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/test" {
		t.Fatalf("got %v", got)
	}
}

func TestTheBeaconHasNoPrefixWhenAPIIsTheFirstGroup(t *testing.T) {
	client := beaconApp(t, "cache", withEnv(map[string]string{"SIMPLESTATS_MIDDLEWARE_GROUPS": "api"}))
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/docs").Get("/assets/v").AssertOK()

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/docs" {
		t.Fatalf("got %v", got)
	}
}

func TestBeaconPingsCountAsPageViews(t *testing.T) {
	client := beaconApp(t, "cache", withEnv(map[string]string{"QUEUE_CONNECTION": "database"}))
	queued := queuetest.New(client)

	ping(client, "Referer", "http://localhost/landing").Get("/assets/v").AssertOK()
	ping(client, "Referer", "http://localhost/pricing").Get("/assets/v").AssertOK()
	ping(client, "Referer", "http://localhost/admin").Get("/assets/v").AssertOK()
	ping(client, "Referer", "http://localhost/docs", "Purpose", "prefetch").Get("/assets/v").AssertOK()

	if got := pages(flushedViews(t, client, queued)); len(got) != 2 || got["/landing"] != 1 || got["/pricing"] != 1 {
		t.Fatalf("got %v", got)
	}
}
