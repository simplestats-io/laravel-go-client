package simplestats_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"go.laravel.com/auth"
	"go.laravel.com/cache"
	"go.laravel.com/date"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	simplestats "github.com/simplestats-io/laravel-go-client"
)

func pageViewRoutes(route *routing.Router) {
	for _, path := range []string{"/", "/pricing", "/docs", "/admin/users", "/logo.png"} {
		route.Get(path, text("<html>"))
	}
	route.Get("/dashboard-inertia", func(r *web.Request) *web.Response {
		res := web.JSON(map[string]any{"component": "Dashboard"})
		res.Header.Set("X-Inertia", "true")

		return res
	})
	route.Get("/json", func(*web.Request) *web.Response { return web.JSON(map[string]any{}) })
	route.Get("/missing", func(*web.Request) *web.Response { return web.HTML("gone").WithStatus(http.StatusNotFound) })
	route.Get("/invoice", func(*web.Request) *web.Response {
		res := web.HTML("<html>")
		res.Header.Set("Content-Disposition", "attachment; filename=a.html")

		return res
	})
	route.Middleware(auth.Authenticate{}).Get("/account", text("<html>"))
}

func pageViewApp(t testing.TB, setups ...setup) *laraveltest.Client {
	t.Helper()

	setups = append([]setup{
		withRoutes(pageViewRoutes),
		withEnv(map[string]string{"SIMPLESTATS_TRACKING_STORAGE": "cache", "QUEUE_CONNECTION": "database"}),
	}, setups...)

	return newApp(t, setups...)
}

// browser is a visitor's browser: navigations carry the document headers.
func browser(client *laraveltest.Client) *laraveltest.Client {
	return client.WithIP("8.8.8.8").
		WithHeader("User-Agent", chrome).
		WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("Sec-Fetch-Dest", "document").
		WithHeader("Accept", "text/html")
}

func flushedViews(t testing.TB, client *laraveltest.Client, queued *queuetest.Fake) []simplestats.View {
	t.Helper()

	if err := client.Tick(simplestats.FlushTick); err != nil {
		t.Fatal(err)
	}

	var views []simplestats.View
	for _, job := range queued.Pushed[simplestats.SendPageViews]() {
		views = append(views, job.Job.Views...)
	}

	return views
}

func pages(views []simplestats.View) map[string]int {
	counted := map[string]int{}
	for _, v := range views {
		counted[v.P] += v.N
	}

	return counted
}

func TestDocumentInertiaAndBoostedPageLoadsAreCounted(t *testing.T) {
	client := pageViewApp(t)
	queued := queuetest.New(client)
	b := browser(client)

	b.Get("/pricing").AssertOK()
	b.WithHeader("X-Inertia", "true").WithHeader("Sec-Fetch-Dest", "empty").Get("/dashboard-inertia").AssertOK()
	b.WithHeader("Hx-Request", "true").WithHeader("Hx-Boosted", "true").WithHeader("Sec-Fetch-Dest", "empty").Get("/docs").AssertOK()

	want := map[string]int{"/pricing": 1, "/dashboard-inertia": 1, "/docs": 1}
	if got := pages(flushedViews(t, client, queued)); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRequestsThatAreNoPageViewsAreNotCounted(t *testing.T) {
	client := pageViewApp(t)
	queued := queuetest.New(client)
	b := browser(client)

	// The first request tracks the visitor and counts as its first view.
	b.Get("/")

	b.Post("/pricing", nil)
	b.WithHeader("Sec-Purpose", "prefetch").Get("/pricing")
	b.WithHeader("Sec-Fetch-Dest", "empty").Get("/json")
	b.WithHeader("X-Inertia", "true").WithHeader("X-Inertia-Partial-Component", "Dashboard").Get("/dashboard-inertia")
	b.WithHeader("Hx-Request", "true").WithHeader("Sec-Fetch-Dest", "empty").Get("/docs")
	b.WithHeader("X-Livewire", "1").Get("/docs")
	b.Get("/missing")
	b.Get("/json")
	b.Get("/invoice")
	b.Get("/admin/users")
	b.Get("/%61dmin/users")
	b.Get("/logo.png")
	b.Get("/account")

	if got := pages(flushedViews(t, client, queued)); !reflect.DeepEqual(got, map[string]int{"/": 1}) {
		t.Fatalf("got %v", got)
	}
}

func TestRoutesBehindTheAuthMiddlewareAreNoPageViews(t *testing.T) {
	client := pageViewApp(t, withRoutes(func(route *routing.Router) {
		pageViewRoutes(route)
		route.Get("/login", func(r *web.Request) *web.Response {
			user := User{Email: "taylor@laravel.com", Verified: true}
			if err := createModel(r, &user); err != nil {
				return web.Fail(err)
			}
			if err := auth.Login(r, &user, false); err != nil {
				return web.Fail(err)
			}

			return web.HTML("<html>")
		})
	}))
	queued := queuetest.New(client)
	b := browser(client)

	b.Get("/login").AssertOK()
	b.Get("/account").AssertOK()
	b.Get("/pricing").AssertOK()

	if got := pages(flushedViews(t, client, queued)); !reflect.DeepEqual(got, map[string]int{"/login": 1, "/pricing": 1}) {
		t.Fatalf("got %v", got)
	}
}

func TestRoutesBehindARequestGuardAreNoPageViews(t *testing.T) {
	client := pageViewApp(t, withRoutes(func(route *routing.Router) {
		pageViewRoutes(route)
		guard := auth.Via(func(*web.Request) (*User, error) {
			return &User{ID: 1, Email: "taylor@laravel.com"}, nil
		})
		route.Middleware(guard).Get("/token-area", text("<html>"))
	}))
	queued := queuetest.New(client)
	b := browser(client)

	b.Get("/pricing").AssertOK()
	b.Get("/token-area").AssertOK()
	b.WithHeader("Sec-Fetch-Dest", "empty").WithHeader("X-Page", "/docs").Get("/token-area").AssertOK()

	if got := pages(flushedViews(t, client, queued)); !reflect.DeepEqual(got, map[string]int{"/pricing": 1}) {
		t.Fatalf("got %v", got)
	}
}

func TestTheTickQueuesTheBufferAsOneBatch(t *testing.T) {
	client := pageViewApp(t)
	queued := queuetest.New(client)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	client.TravelTo(start)
	b := browser(client)

	b.Get("/pricing")
	client.TravelTo(start.Add(time.Second))
	b.Get("/docs")

	if got := simplestats.Buffered(client.Context()); got != 2 {
		t.Fatalf("got %d buffered views, want 2", got)
	}

	views := flushedViews(t, client, queued)
	jobs := queued.Pushed[simplestats.SendPageViews]()
	if len(jobs) != 1 {
		t.Fatalf("got %d batches, want 1", len(jobs))
	}

	job := jobs[0]
	payload := job.Job.Payload()
	hash := sent(t, queued, "stats-visitor")[0]["visitor_hash"].(string)
	want := []simplestats.View{
		{H: hash, T: start.Unix(), N: 1, P: "/docs"},
		{H: hash, T: start.Unix(), N: 1, P: "/pricing"},
	}
	if !reflect.DeepEqual(views, want) || job.Queue != "default" ||
		!reflect.DeepEqual(payload["meta"], map[string]any{"mode": "worker"}) || len(job.Job.BatchID) != 36 {
		t.Fatalf("got %+v on queue %q with %v", views, job.Queue, payload)
	}

	if err := client.Tick(simplestats.FlushTick); err != nil {
		t.Fatal(err)
	}
	queued.AssertPushedTimes[simplestats.SendPageViews](1)
}

func batch() simplestats.SendPageViews {
	return simplestats.SendPageViews{
		BatchID: "0195c0de-0000-7000-8000-000000000001",
		Views:   []simplestats.View{{H: "0123456789abcdef0123456789abcdef", T: 1_796_119_200, N: 2, P: "/a"}},
	}
}

func TestTheBatchIsSentToTheViewsEndpoint(t *testing.T) {
	client := pageViewApp(t)
	api := httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{"accepted": 1}))

	client.Attempt(batch()).AssertSucceeded()

	api.AssertSent(func(req *httpclienttest.Request) bool {
		want := map[string]any{
			"batch_id": "0195c0de-0000-7000-8000-000000000001",
			"views":    []any{map[string]any{"h": "0123456789abcdef0123456789abcdef", "t": float64(1_796_119_200), "n": float64(2), "p": "/a"}},
			"meta":     map[string]any{"mode": "worker"},
		}

		return req.URL == "https://simplestats.test/api/v1/stats-views" &&
			req.HasHeader("Authorization", "Bearer test-token") &&
			reflect.DeepEqual(req.Data(), want)
	})
}

func TestRetriesKeepTheBatchIDAndStayBelowADay(t *testing.T) {
	client := pageViewApp(t)
	api := httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(503))

	client.Attempt(batch()).AssertReleasedAfter(5 * time.Second)
	client.Attempt(batch(), queuetest.Number(5)).AssertReleasedAfter(time.Hour)
	client.Attempt(batch(), queuetest.Number(8)).AssertReleasedAfter(12 * time.Hour)
	client.Attempt(batch(), queuetest.Number(9)).AssertDeleted()

	api.AssertSentCount(4)
	api.AssertNotSent(func(req *httpclienttest.Request) bool {
		return req.Data()["batch_id"] != "0195c0de-0000-7000-8000-000000000001"
	})
}

func TestARejectedBatchIsDropped(t *testing.T) {
	client := pageViewApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(422))

	client.Attempt(batch()).AssertDeleted()
}

func TestAPauseAnswerStopsCountingAndSendingUntilItExpires(t *testing.T) {
	client := pageViewApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{"pause": 3600}))
	queued := queuetest.New(client, queuetest.Only(simplestats.SendPageViews{}))
	client.Freeze()

	client.Attempt(batch()).AssertSucceeded()

	ctx := client.Context()
	until, found, err := cache.Get[int64](ctx, "simplestats:page_views:paused_until")
	if err != nil || !found || until != date.Now(ctx).Unix()+3600 {
		t.Fatalf("got %d, %v, %v", until, found, err)
	}

	browser(client).Get("/pricing")
	if views := flushedViews(t, client, queued); len(views) != 0 {
		t.Fatalf("views were counted during the pause: %v", views)
	}

	client.Travel(61 * time.Minute)
	browser(client).Get("/docs")
	if views := flushedViews(t, client, queued); len(views) != 1 {
		t.Fatalf("got %v", views)
	}
}

func TestAPausedBatchIsNotSent(t *testing.T) {
	client := pageViewApp(t)
	api := httpclienttest.New(client)

	ctx := client.Context()
	if err := cache.Put(ctx, "simplestats:page_views:paused_until", date.Now(ctx).Unix()+600, 10*time.Minute); err != nil {
		t.Fatal(err)
	}

	client.Attempt(batch()).AssertSucceeded()
	api.AssertNothingSent()
}

func TestAPauseFromAnotherProcessClearsTheBuffer(t *testing.T) {
	client := pageViewApp(t)
	queued := queuetest.New(client)

	browser(client).Get("/pricing")

	ctx := client.Context()
	if err := cache.Put(ctx, "simplestats:page_views:paused_until", date.Now(ctx).Unix()+600, 10*time.Minute); err != nil {
		t.Fatal(err)
	}

	if views := flushedViews(t, client, queued); len(views) != 0 {
		t.Fatalf("got %v", views)
	}
}

func TestPageViewsAreOffOnTheSyncQueueAndCanBeDisabled(t *testing.T) {
	for _, env := range []map[string]string{
		{"QUEUE_CONNECTION": "sync"},
		{"SIMPLESTATS_PAGE_VIEWS": "false"},
	} {
		client := pageViewApp(t, withEnv(env))
		queued := queuetest.New(client)

		browser(client).Get("/pricing")
		browser(client).Get("/docs")

		if got := simplestats.Buffered(client.Context()); got != 0 {
			t.Errorf("%v: got %d buffered views", env, got)
		}
		queued.AssertNotPushed[simplestats.SendPageViews]()
	}
}

func TestTheQueryOfAForwardedPageIsIgnored(t *testing.T) {
	client := pageViewApp(t)
	queued := queuetest.New(client)
	b := browser(client).WithHeader("Sec-Fetch-Dest", "empty")

	b.WithHeader("X-Page", "/pricing?download=logo.png").Get("/json").AssertOK()
	b.WithHeader("X-Page", "/admin/users?tab=a.png").Get("/json").AssertOK()

	if got := pages(flushedViews(t, client, queued)); !reflect.DeepEqual(got, map[string]int{"/pricing": 1}) {
		t.Fatalf("got %v", got)
	}
}
