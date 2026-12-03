package simplestats_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/date"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	simplestats "github.com/simplestats-io/laravel-go-client"
	"github.com/simplestats-io/laravel-go-client/internal/rules"
)

func visitorRoutes(route *routing.Router) {
	for _, path := range []string{"/test", "/blog", "/pricing", "/admin/users"} {
		route.Get(path, text("ok"))
	}
	route.Get("/missing", func(*web.Request) *web.Response {
		return web.HTML("gone").WithStatus(http.StatusNotFound)
	})
	route.Get("/visit", func(r *web.Request) *web.Response {
		visitor, _ := simplestats.CurrentVisitor(r)

		return web.Text(visitor.Hash)
	})
	route.Get("/register", func(r *web.Request) *web.Response {
		user := User{Email: "taylor@laravel.com", Verified: true}
		if err := model.Create(r, &user); err != nil {
			return web.Fail(err)
		}

		return web.HTML("ok")
	})
}

func visitorApp(t testing.TB, storage string, setups ...setup) *laraveltest.Client {
	t.Helper()

	setups = append([]setup{
		withRoutes(visitorRoutes),
		withOptions(simplestats.TrackUsers[User]()),
		withEnv(map[string]string{"SIMPLESTATS_TRACKING_STORAGE": storage}),
	}, setups...)

	return newApp(t, setups...)
}

// visit is a browser-like page request from a public IP.
func visit(client *laraveltest.Client, path string, headers ...string) *laraveltest.Client {
	c := client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate")
	for i := 0; i < len(headers); i += 2 {
		c = c.WithHeader(headers[i], headers[i+1])
	}
	c.Get(path)

	return c
}

func onlyVisitor(t testing.TB, queued *queuetest.Fake) map[string]any {
	t.Helper()

	visitors := sent(t, queued, "stats-visitor")
	if len(visitors) != 1 {
		t.Fatalf("expected exactly one visitor, got %v", visitors)
	}

	return visitors[0]
}

func TestTheVisitorPayloadIsSent(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	visit(client, "/test?utm_source=newsletter&utm_medium=email&utm_campaign=spring&utm_term=seo&utm_content=hero",
		"Referer", "https://www.google.com/search?q=x")

	payload := onlyVisitor(t, queued)
	now := date.Now(client.Context())
	day := now.UTC().Format("2006-01-02")
	hash := rules.VisitorHash("8.8.8.8", chrome, day, config.From(client.Context()).App.Key)

	want := map[string]any{
		"visitor_hash":   hash,
		"ip":             "8.8.8.8",
		"user_agent":     "Mozilla%2F5.0+%28Macintosh%3B+Intel+Mac+OS+X+10_15_7%29+AppleWebKit%2F537.36+%28KHTML%2C+like+Gecko%29+Chrome%2F129.0.0.0+Safari%2F537.36",
		"track_referer":  "google.com",
		"track_source":   "newsletter",
		"track_medium":   "email",
		"track_campaign": "spring",
		"track_term":     "seo",
		"track_content":  "hero",
		"page_entry":     "/test",
		"properties":     map[string]any{},
		"time":           payload["time"],
	}
	if !reflect.DeepEqual(payload, want) {
		t.Fatalf("got %v\nwant %v", payload, want)
	}

	if time, _ := payload["time"].(string); !strings.HasPrefix(time, day) || !strings.HasSuffix(time, " +00:00") || len(time) != 26 {
		t.Fatalf("got time %q", time)
	}
}

func TestReferersAreReducedToForeignHosts(t *testing.T) {
	cases := map[string]any{
		"https://fake.test":            "fake.test",
		"https://www.fake.test":        "fake.test",
		"www.fake.test":                "fake.test",
		"fake.test":                    "fake.test",
		"https://my-app.test/login":    nil,
		"https://app.test":             "app.test",
		"https://account.my-app.test":  "account.my-app.test",
		"https://www.my-app.test/home": nil,
	}

	for referer, want := range cases {
		client := visitorApp(t, "cache")
		queued := queuetest.New(client)

		visit(client, "/test", "Referer", referer)

		if got := onlyVisitor(t, queued)["track_referer"]; got != want {
			t.Errorf("%s: got %v, want %v", referer, got, want)
		}
	}
}

func TestTheForwardedDocumentRefererWins(t *testing.T) {
	cases := []struct {
		path    string
		headers []string
		want    any
	}{
		{"/test", []string{"Referer", "https://wrong.test", "X-Document-Referer", "https://google.com"}, "google.com"},
		{"/test?document_referer=https%3A%2F%2Fduckduckgo.com", nil, "duckduckgo.com"},
		{"/test?document_referer=https%3A%2F%2Fmy-app.test%2Flogin", nil, nil},
	}

	for _, c := range cases {
		client := visitorApp(t, "cache")
		queued := queuetest.New(client)

		visit(client, c.path, c.headers...)

		if got := onlyVisitor(t, queued)["track_referer"]; got != c.want {
			t.Errorf("%s: got %v, want %v", c.path, got, c.want)
		}
	}
}

func TestTheRefererIsNeverReadFromTheQueryAndRefStaysASource(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	visit(client, "/test?referer=newsletter&referrer=https%3A%2F%2Fnews.ycombinator.com")

	payload := onlyVisitor(t, queued)
	if payload["track_source"] != nil || payload["track_referer"] != nil {
		t.Fatalf("got %v", payload)
	}

	client = visitorApp(t, "cache")
	queued = queuetest.New(client)

	visit(client, "/test?ref=newsletter")

	payload = onlyVisitor(t, queued)
	if payload["track_source"] != "newsletter" || payload["track_referer"] != nil {
		t.Fatalf("got %v", payload)
	}
}

func TestTrackingCodesAreReadFromHeaders(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	visit(client, "/test", "X-Utm-Source", "twitter", "X-Utm-Campaign", "launch")

	payload := onlyVisitor(t, queued)
	if payload["track_source"] != "twitter" || payload["track_campaign"] != "launch" {
		t.Fatalf("got %v", payload)
	}
}

func TestTheEntryPageComesFromAForwardedPage(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)
	visit(client, "/test", "X-Page", "/landing")
	if got := onlyVisitor(t, queued)["page_entry"]; got != "/landing" {
		t.Errorf("got %v", got)
	}

	client = visitorApp(t, "cache")
	queued = queuetest.New(client)
	visit(client, "/test?page=/pricing")
	if got := onlyVisitor(t, queued)["page_entry"]; got != "/pricing" {
		t.Errorf("got %v", got)
	}
}

func TestAPaginationPageParameterIsNoEntryPage(t *testing.T) {
	for _, query := range []string{"page=2", "page%5Bnumber%5D=2&page%5Bsize%5D=10"} {
		client := visitorApp(t, "cache")
		queued := queuetest.New(client)

		visit(client, "/blog?"+query)

		if got := onlyVisitor(t, queued)["page_entry"]; got != "/blog" {
			t.Errorf("%s: got %v", query, got)
		}
	}
}

func TestAVisitorIsTrackedOncePerDay(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	visit(client, "/test")
	visit(client, "/blog")
	if got := len(sent(t, queued, "stats-visitor")); got != 1 {
		t.Fatalf("got %d visitors, want 1", got)
	}

	client.Travel(24 * time.Hour)

	visit(client, "/blog")
	if got := len(sent(t, queued, "stats-visitor")); got != 2 {
		t.Fatalf("got %d visitors, want 2", got)
	}
}

func TestTheVisitorIsKeptInTheSessionByDefault(t *testing.T) {
	client := visitorApp(t, "session")
	queued := queuetest.New(client)

	visit(client, "/test")

	// Another IP in the same session is still the same visitor.
	client.WithIP("1.1.1.1").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").Get("/blog").AssertOK()

	if got := len(sent(t, queued, "stats-visitor")); got != 1 {
		t.Fatalf("got %d visitors, want 1", got)
	}
}

func TestErrorResponsesAreSkippedAndTheNextSuccessfulRequestIsTracked(t *testing.T) {
	for _, storage := range []string{"cache", "session"} {
		client := visitorApp(t, storage)
		queued := queuetest.New(client)

		visit(client, "/missing")
		if got := len(sent(t, queued, "stats-visitor")); got != 0 {
			t.Fatalf("%s: an error page was tracked", storage)
		}

		visit(client, "/pricing")
		if got := onlyVisitor(t, queued)["page_entry"]; got != "/pricing" {
			t.Fatalf("%s: got %v", storage, got)
		}
	}
}

func TestBotsHeadlessBrowsersAndMissingUserAgentsAreNotTracked(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	for _, userAgent := range []string{
		"Googlebot/2.1 (+http://www.google.com/bot.html)",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/125.0.0.0 Safari/537.36",
		"curl/8.4.0",
		"Mozilla/5.0 " + strings.Repeat("x", 1100),
	} {
		client.WithIP("8.8.8.8").WithHeader("User-Agent", userAgent).WithHeader("Sec-Fetch-Mode", "navigate").Get("/test").AssertOK()
	}
	client.WithIP("8.8.8.8").WithHeader("User-Agent", "").Get("/test").AssertOK()

	queued.AssertNothingPushed()
}

func TestAnOwnBotDetectorReplacesTheHeuristic(t *testing.T) {
	var asked []string
	client := visitorApp(t, "cache", withOptions(simplestats.DetectBots(func(userAgent string) bool {
		asked = append(asked, userAgent)

		return strings.Contains(userAgent, "Chrome")
	})))
	queued := queuetest.New(client)

	visit(client, "/test")
	client.WithIP("8.8.4.4").WithHeader("User-Agent", "curl/8.4.0").Get("/test")

	visitors := sent(t, queued, "stats-visitor")
	if len(visitors) != 1 || visitors[0]["ip"] != "8.8.4.4" {
		t.Fatalf("got %v", visitors)
	}
	if len(asked) != 2 {
		t.Fatalf("the detector was asked %d times, want 2", len(asked))
	}
}

func TestModernChromiumWithoutSecFetchHeadersIsNotTracked(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).Get("/test").AssertOK()

	queued.AssertNothingPushed()
}

func TestBrowsersWithoutSecFetchSupportAreTracked(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	client.WithIP("8.8.8.8").WithHeader("User-Agent", safari).Get("/test").AssertOK()
	client.WithIP("1.1.1.1").WithHeader("User-Agent",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_14_6) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/79.0.3945.130 Safari/537.36").
		Get("/test").AssertOK()

	if got := len(sent(t, queued, "stats-visitor")); got != 2 {
		t.Fatalf("got %d visitors, want 2", got)
	}
}

func TestPrefetchesAreNotTracked(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	for _, header := range [][2]string{
		{"Sec-Purpose", "prefetch"},
		{"Sec-Purpose", "prefetch;prerender"},
		{"Purpose", "prefetch"},
		{"X-Moz", "prefetch"},
	} {
		visit(client, "/test", header[0], header[1])
	}

	queued.AssertNothingPushed()
}

func TestExceptPathsAndNonGetRequestsAreNotTracked(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	visit(client, "/admin/users")
	visit(client, "/test", "X-Page", "/admin/settings")
	client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").Post("/test", nil)

	queued.AssertNothingPushed()
}

func TestBlockedIPsAreNotTrackedAlsoBehindAProxy(t *testing.T) {
	client := visitorApp(t, "cache", withEnv(map[string]string{"SIMPLESTATS_BLOCKED_IPS": "8.8.8.8,203.0.113.0/24"}))
	queued := queuetest.New(client)

	visit(client, "/test")
	client.WithIP("10.0.0.1").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("X-Real-IP", "203.0.113.50").Get("/test").AssertOK()

	queued.AssertNothingPushed()
}

func TestTheIPIsResolvedFromProxyHeaders(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	client.WithIP("172.17.0.1").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("X-Real-IP", "203.0.113.9").
		WithHeader("True-Client-IP", "192.168.1.1, 203.0.113.3").
		Get("/test").AssertOK()

	if got := onlyVisitor(t, queued)["ip"]; got != "203.0.113.3" {
		t.Fatalf("got %v", got)
	}
}

func TestUntrustedForwardedForHeadersAreIgnored(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	client.WithIP("172.17.0.1").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("X-Forwarded-For", "203.0.113.9").
		Get("/test").AssertOK()

	if got := onlyVisitor(t, queued)["ip"]; got != "172.17.0.1" {
		t.Fatalf("got %v, want the peer: X-Forwarded-For of an untrusted peer is spoofable", got)
	}
}

func TestAUserAgentWithBytesOutsideUTF8IsHashedAndSentAsIs(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)
	userAgent := "Mozilla/5.0 (Linux; Android 13; Gr\xe4t) Firefox/128.0"

	client.WithIP("8.8.8.8").WithHeader("User-Agent", userAgent).Get("/test").AssertOK()

	payload := onlyVisitor(t, queued)
	day := date.Now(client.Context()).UTC().Format("2006-01-02")
	if got := payload["user_agent"]; got != "Mozilla%2F5.0+%28Linux%3B+Android+13%3B+Gr%E4t%29+Firefox%2F128.0" {
		t.Fatalf("got %v", got)
	}
	if got := payload["visitor_hash"]; got != rules.VisitorHash("8.8.8.8", userAgent, day, config.From(client.Context()).App.Key) {
		t.Fatalf("got %v", got)
	}
}

func TestTheVisitorAndItsAttributionAreVisibleInsideTheRequest(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)

	first := client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		Get("/visit?utm_source=newsletter")
	if first.Body == "" || first.Body != onlyVisitor(t, queued)["visitor_hash"] {
		t.Fatalf("got %q", first.Body)
	}

	if _, ok := simplestats.CurrentVisitor(client.Context()); ok {
		t.Fatal("there is no visitor outside a request")
	}

	// Later requests of the visitor see the stored attribution, not their own query.
	visit(client, "/register?utm_source=other")

	registration := sent(t, queued, "stats-user")[0]
	if registration["visitor_hash"] != first.Body || registration["track_source"] != "newsletter" {
		t.Fatalf("got %v", registration)
	}
}

func TestVisitorPropertiesAreStoredForTrackedVisitorsOnly(t *testing.T) {
	client := visitorApp(t, "cache", withRoutes(func(route *routing.Router) {
		visitorRoutes(route)
		route.Get("/newsletter", func(r *web.Request) *web.Response {
			visitor, _ := simplestats.CurrentVisitor(r)
			simplestats.TrackCustomProperties(r, map[string]any{"newsletter": true}, visitor)
			simplestats.TrackCustomProperties(r, map[string]any{"plan": "pro"}, simplestats.Visitor{Hash: "unknown"})

			return web.HTML("ok")
		})
	}))
	queued := queuetest.New(client)

	visit(client, "/test")
	visit(client, "/newsletter")
	visit(client, "/register")

	if got := len(sent(t, queued, "stats-custom-properties")); got != 1 {
		t.Fatalf("got %d custom properties, want 1", got)
	}
	registration := sent(t, queued, "stats-user")[0]
	want := map[string]any{"newsletter": true, "domain": "laravel.com"}
	if !reflect.DeepEqual(registration["properties"], want) {
		t.Fatalf("got %v", registration["properties"])
	}
}

func TestVisitorsWithARefererTheAPIFlaggedAreSkipped(t *testing.T) {
	client := visitorApp(t, "cache")
	httpclienttest.New(client).Respond("simplestats.test/*",
		httpclienttest.JSON(map[string]any{"skip": []any{map[string]any{"type": "referer", "value": "spam.test", "ttl": 3600}}}))

	client.Attempt(simplestats.SendAPIRequest{Endpoint: "stats-visitor", Payload: []byte(`{"visitor_hash":"abc"}`)}).AssertSucceeded()

	queued := queuetest.New(client)

	visit(client, "/test", "Referer", "https://www.Shop.Spam.test/page")
	// The skipped visitor stays untracked on its next requests without the referer.
	visit(client, "/test")
	queued.AssertNothingPushed()

	client.WithIP("1.2.3.4").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("Referer", "https://notspam.test").Get("/test").AssertOK()
	if got := onlyVisitor(t, queued)["track_referer"]; got != "notspam.test" {
		t.Fatalf("got %v", got)
	}
}

func TestSkipHintsOfOtherEndpointsAndUnknownTypesAreIgnored(t *testing.T) {
	client := visitorApp(t, "cache")
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{"skip": []any{
		map[string]any{"type": "referer", "value": "spam.test", "ttl": 3600},
		map[string]any{"type": "ip", "value": "8.8.8.8", "ttl": 60},
	}}))

	client.Attempt(simplestats.SendAPIRequest{Endpoint: "stats-user", Payload: []byte(`{"id":1}`)}).AssertSucceeded()

	queued := queuetest.New(client)
	visit(client, "/test", "Referer", "https://spam.test")

	if got := onlyVisitor(t, queued)["track_referer"]; got != "spam.test" {
		t.Fatalf("got %v", got)
	}
}

func TestVisitorTrackedCarriesThePayload(t *testing.T) {
	client := visitorApp(t, "cache")
	queuetest.New(client)
	dispatched := eventtest.New(client, eventtest.Only(simplestats.VisitorTracked{}))

	visit(client, "/test?utm_source=newsletter")

	dispatched.AssertDispatched(func(e simplestats.VisitorTracked) bool {
		return e.Payload["track_source"] == "newsletter" && e.Payload["page_entry"] == "/test"
	})
}

func TestRequestsWithoutASessionAreSkippedInSessionStorage(t *testing.T) {
	client := visitorApp(t, "session",
		withEnv(map[string]string{"SIMPLESTATS_MIDDLEWARE_GROUPS": "api"}),
		withAPIRoute("/ping"),
	)
	queued := queuetest.New(client)

	visit(client, "/api/ping")
	visit(client, "/api/ping")

	if got := len(sent(t, queued, "stats-visitor")); got != 0 {
		t.Fatalf("got %d visitors, want 0", got)
	}
}

func TestTheAPIGroupIsTrackedWithCacheStorage(t *testing.T) {
	client := visitorApp(t, "cache",
		withEnv(map[string]string{"SIMPLESTATS_MIDDLEWARE_GROUPS": "api,api"}),
		withAPIRoute("/ping"),
	)
	queued := queuetest.New(client)

	visit(client, "/api/ping", "Accept", "application/json")

	if got := onlyVisitor(t, queued)["page_entry"]; got != "/api/ping" {
		t.Fatalf("got %v", got)
	}
}

func TestDuplicateMiddlewareGroupsTrackOnce(t *testing.T) {
	client := visitorApp(t, "cache", withEnv(map[string]string{"SIMPLESTATS_MIDDLEWARE_GROUPS": "web,web"}))
	queued := queuetest.New(client)

	visit(client, "/test")

	onlyVisitor(t, queued)
}

func TestAnApplicationCanRemoveTheMiddleware(t *testing.T) {
	client := visitorApp(t, "cache", withAppMiddleware(func(m *laravel.Middleware) {
		m.Remove(simplestats.Track{})
	}))
	queued := queuetest.New(client)

	visit(client, "/test")

	queued.AssertNothingPushed()
}

func TestLongTrackingValuesAreCutBeforeTheyAreStoredAndSent(t *testing.T) {
	client := visitorApp(t, "cache")
	queued := queuetest.New(client)
	long := strings.Repeat("ä", 5000)

	visit(client, "/test?utm_source="+long+"&utm_campaign="+long, "X-Page", "/"+long)
	visit(client, "/register")

	for _, payload := range []map[string]any{onlyVisitor(t, queued), sent(t, queued, "stats-user")[0]} {
		for _, field := range []string{"track_source", "track_campaign", "page_entry"} {
			value, _ := payload[field].(string)
			if got := utf8.RuneCountInString(value); got != 255 {
				t.Fatalf("%s has %d characters, want 255", field, got)
			}
		}
	}
}

func TestPropertiesAreCutToWhatTheAPIKeeps(t *testing.T) {
	client := visitorApp(t, "cache", withOptions(simplestats.ResolveVisitorProperties(func(*web.Request) (map[string]any, error) {
		properties := map[string]any{"a_nested": map[string]any{"x": 1}, "a_long": strings.Repeat("x", 1000)}
		for i := range 60 {
			properties[fmt.Sprintf("p%02d", i)] = i
		}

		return properties, nil
	})))
	queued := queuetest.New(client)

	visit(client, "/test")

	properties, _ := onlyVisitor(t, queued)["properties"].(map[string]any)
	if len(properties) != 50 {
		t.Fatalf("got %d properties, want 50", len(properties))
	}
	if _, ok := properties["a_nested"]; ok {
		t.Fatal("nested values are never stored by the API")
	}
	if got := len(properties["a_long"].(string)); got != 252 {
		t.Fatalf("got a value of %d characters, want 252", got)
	}
}

func TestEmptyCustomPropertiesAreNotSent(t *testing.T) {
	client := visitorApp(t, "cache", withRoutes(func(route *routing.Router) {
		visitorRoutes(route)
		route.Get("/empty", func(r *web.Request) *web.Response {
			visitor, _ := simplestats.CurrentVisitor(r)
			simplestats.TrackCustomProperties(r, map[string]any{}, visitor)

			return web.HTML("ok")
		})
	}))
	queued := queuetest.New(client)

	visit(client, "/empty")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSkipHintLookupsAreBounded(t *testing.T) {
	client := visitorApp(t, "cache")
	httpclienttest.New(client).Respond("simplestats.test/*",
		httpclienttest.JSON(map[string]any{"skip": []any{map[string]any{"type": "referer", "value": "spam.test", "ttl": 1e30}}}))
	client.Attempt(simplestats.SendAPIRequest{Endpoint: "stats-visitor", Payload: []byte(`{"visitor_hash":"abc"}`)}).AssertSucceeded()
	queued := queuetest.New(client)

	// A huge ttl is capped instead of overflowing into an expired entry.
	deep := strings.Repeat("a.", 30) + "spam.test"
	visit(client, "/test", "Referer", "https://"+deep+"/page")
	queued.AssertNothingPushed()

	// Longer than any DNS name: not looked up at all, so tracked.
	long := strings.Repeat("a", 250) + ".spam.test"
	client.WithIP("1.2.3.4").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("Referer", "https://"+long).Get("/test").AssertOK()
	if got := len(sent(t, queued, "stats-visitor")); got != 1 {
		t.Fatalf("got %d visitors, want 1", got)
	}

	if got := simplestats.SkipCandidates("referer", deep); len(got) != 9 || got[len(got)-1] != "spam.test" {
		t.Fatalf("got %d candidates: %v", len(got), got)
	}
}
