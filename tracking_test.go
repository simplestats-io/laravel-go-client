package simplestats_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/db"
	"go.laravel.com/eventtest"
	"go.laravel.com/httpclienttest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	simplestats "github.com/simplestats-io/laravel-go-client"
)

func createUser(t testing.TB, ctx context.Context, email string, verified bool) User {
	t.Helper()

	user := User{Email: email, Verified: verified}
	if err := model.Create(ctx, &user); err != nil {
		t.Fatal(err)
	}

	return user
}

func trackingApp(t testing.TB, setups ...setup) *laraveltest.Client {
	t.Helper()

	setups = append([]setup{
		withOptions(simplestats.TrackUsers[User](), simplestats.TrackPayments[Payment]()),
		withRoutes(trackingRoutes(t)),
	}, setups...)

	return newApp(t, setups...)
}

func trackingRoutes(t testing.TB) func(route *routing.Router) {
	return func(route *routing.Router) {
		route.Get("/register", func(r *web.Request) *web.Response {
			createUser(t, r, "taylor@laravel.com", true)

			return web.HTML("ok")
		})
		route.Get("/register-failing", func(r *web.Request) *web.Response {
			createUser(t, r, "taylor@laravel.com", true)

			return web.HTML("error").WithStatus(http.StatusInternalServerError)
		})
		route.Get("/failing", func(*web.Request) *web.Response {
			return web.HTML("error").WithStatus(http.StatusInternalServerError)
		})
		route.Get("/login", func(r *web.Request) *web.Response {
			user := createUser(t, r, "taylor@laravel.com", true)
			if err := auth.Login(r, &user, false); err != nil {
				return web.Fail(err)
			}

			return web.HTML("ok")
		})
	}
}

func browse(client *laraveltest.Client, path string) {
	client.WithIP("8.8.8.8").
		WithHeader("User-Agent", chrome).
		WithHeader("Sec-Fetch-Mode", "navigate").
		Get(path)
}

func TestACreatedUserIsTrackedAsARegistration(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)

	user := createUser(t, client.Context(), "taylor@laravel.com", true)

	payloads := sent(t, queued, "stats-user")
	if len(payloads) != 1 {
		t.Fatalf("got %d registrations, want 1", len(payloads))
	}

	want := map[string]any{
		"id":             float64(user.ID),
		"ip":             nil,
		"user_agent":     nil,
		"track_referer":  nil,
		"track_source":   nil,
		"track_medium":   nil,
		"track_campaign": nil,
		"track_term":     nil,
		"track_content":  nil,
		"page_entry":     nil,
		"add_login":      false,
		"visitor_hash":   nil,
		"time":           simplestats.FormatTime(user.CreatedAt),
		"properties":     map[string]any{"domain": "laravel.com"},
	}
	if !reflect.DeepEqual(payloads[0], want) {
		t.Fatalf("got %v\nwant %v", payloads[0], want)
	}
}

func TestTimesAreFormattedInUTCWithTheOffset(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	got := simplestats.FormatTime(time.Date(2026, 12, 1, 20, 30, 0, 0, berlin))

	if got != "2026-12-01 19:30:00 +00:00" {
		t.Fatalf("got %q", got)
	}
}

func TestAUserIsTrackedWithoutItsPropertiesWhenTheyFail(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)

	createUser(t, client.Context(), "broken@laravel.com", true)

	if got := sent(t, queued, "stats-user")[0]["properties"]; !reflect.DeepEqual(got, map[string]any{}) {
		t.Fatalf("got %v", got)
	}
}

func TestARegistrationWaitsForTheTrackingCondition(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", false)
	if got := len(sent(t, queued, "stats-user")); got != 0 {
		t.Fatalf("got %d registrations before the condition passed", got)
	}

	mustUpdate(t, ctx, &user, db.Values{"email": "taylor@example.com"})
	if got := len(sent(t, queued, "stats-user")); got != 0 {
		t.Fatalf("an unrelated update tracked the user")
	}

	mustUpdate(t, ctx, &user, db.Values{"verified": true})
	payloads := sent(t, queued, "stats-user")
	if len(payloads) != 1 || payloads[0]["add_login"] != false {
		t.Fatalf("got %v", payloads)
	}

	mustUpdate(t, ctx, &user, db.Values{"email": "otwell@example.com"})
	if got := len(sent(t, queued, "stats-user")); got != 1 {
		t.Fatalf("got %d registrations, want 1", got)
	}
}

func mustUpdate[M any](t testing.TB, ctx context.Context, m *M, values db.Values) {
	t.Helper()

	if err := model.Update(ctx, m, values); err != nil {
		t.Fatal(err)
	}
}

func TestTheSkippedLoginCountsWhenTheConditionPassesInTheUsersSession(t *testing.T) {
	client := trackingApp(t, withRoutes(func(route *routing.Router) {
		route.Get("/login/{user}", func(r *web.Request) *web.Response {
			id, _ := r.PathInt("user")
			user, err := model.Find[User](r, id)
			if err != nil {
				return web.Fail(err)
			}
			if err := auth.Login(r, &user, false); err != nil {
				return web.Fail(err)
			}

			return web.HTML("ok")
		})
		route.Get("/verify/{user}", func(r *web.Request) *web.Response {
			id, _ := r.PathInt("user")
			user, err := model.Find[User](r, id)
			if err != nil {
				return web.Fail(err)
			}
			if err := model.Update(r, &user, db.Values{"verified": true}); err != nil {
				return web.Fail(err)
			}

			return web.HTML("ok")
		})
	}))
	queued := queuetest.New(client)

	user := createUser(t, client.Context(), "taylor@laravel.com", false)
	client.Get("/login/" + keyOf(user)).AssertOK()
	if got := endpoints(queued); len(got) != 0 {
		t.Fatalf("the login of an unverified user was tracked: %v", got)
	}

	client.Get("/verify/" + keyOf(user)).AssertOK()

	payloads := sent(t, queued, "stats-user")
	if len(payloads) != 1 || payloads[0]["add_login"] != true {
		t.Fatalf("got %v", payloads)
	}

	other := createUser(t, client.Context(), "otwell@laravel.com", false)
	client.Get("/verify/" + keyOf(other)).AssertOK()
	if payloads := sent(t, queued, "stats-user"); len(payloads) != 2 || payloads[1]["add_login"] != false {
		t.Fatalf("got %v", payloads)
	}
}

// PublicUser is known to SimpleStats by a reference of its own, not by its key.
type PublicUser struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Verified  bool      `json:"verified"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (PublicUser) TableName() string { return "users" }

func (u *PublicUser) TrackingID() any { return "user-" + strconv.FormatInt(u.ID, 10) }

func (u *PublicUser) PassesTrackingCondition() bool { return u.Verified }

func (u *PublicUser) WatchTrackingFields() []string { return []string{"verified"} }

func TestTheSkippedLoginCountsForAUserWithATrackingID(t *testing.T) {
	client := newApp(t, withOptions(simplestats.TrackUsers[PublicUser]()), withRoutes(func(route *routing.Router) {
		route.Get("/login", func(r *web.Request) *web.Response {
			user := createUser(t, r, "taylor@laravel.com", false)
			if err := auth.Login(r, &user, false); err != nil {
				return web.Fail(err)
			}

			return web.HTML("ok")
		})
		route.Get("/verify", func(r *web.Request) *web.Response {
			user, err := model.Find[PublicUser](r, int64(1))
			if err != nil {
				return web.Fail(err)
			}
			if err := model.Update(r, &user, db.Values{"verified": true}); err != nil {
				return web.Fail(err)
			}

			return web.HTML("ok")
		})
	}))
	queued := queuetest.New(client)

	client.Get("/login").AssertOK()
	client.Get("/verify").AssertOK()

	payloads := sent(t, queued, "stats-user")
	if len(payloads) != 1 || payloads[0]["id"] != "user-1" || payloads[0]["add_login"] != true {
		t.Fatalf("got %v", payloads)
	}
}

func keyOf(user User) string {
	return strconv.FormatInt(user.ID, 10)
}

func TestTheTrackedEventCarriesThePayload(t *testing.T) {
	client := trackingApp(t)
	queuetest.New(client)
	dispatched := eventtest.New(client, eventtest.Only(simplestats.UserTracked{}))

	user := createUser(t, client.Context(), "taylor@laravel.com", true)

	dispatched.AssertDispatched(func(e simplestats.UserTracked) bool {
		return e.Payload["id"] == user.ID
	})
}

func TestLoginsAreTracked(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	simplestats.TrackLogin(ctx, &user)

	payloads := sent(t, queued, "stats-login")
	if len(payloads) != 1 {
		t.Fatalf("got %v", payloads)
	}
	login := payloads[0]
	if login["stats_user_id"] != float64(user.ID) || login["stats_user_time"] != simplestats.FormatTime(user.CreatedAt) || login["ip"] != nil {
		t.Fatalf("got %v", login)
	}
	if time, _ := login["time"].(string); len(time) != 26 || time[19:] != " +00:00" {
		t.Fatalf("got time %q", time)
	}
}

func TestPaymentsOfUsersAreTracked(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	plan := "pro"
	payment := Payment{UserID: &user.ID, Gross: 1999, Net: 1680, Currency: "EUR", Status: "paid", Plan: &plan}
	if err := model.Create(ctx, &payment); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{
		"id":                    float64(payment.ID),
		"gross":                 float64(1999),
		"net":                   float64(1680),
		"currency":              "EUR",
		"subscription_interval": "month",
		"subscription_plan":     "pro",
		"time":                  simplestats.FormatTime(payment.CreatedAt),
		"stats_user_id":         float64(user.ID),
		"stats_user_time":       simplestats.FormatTime(user.CreatedAt),
	}
	payloads := sent(t, queued, "stats-payment")
	if len(payloads) != 1 || !reflect.DeepEqual(payloads[0], want) {
		t.Fatalf("got %v\nwant %v", payloads, want)
	}
}

func TestPaymentsAreNeverDropped(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	hash := "never-tracked"
	for _, payment := range []Payment{
		{VisitorHash: &hash, Gross: 500, Net: 500, Currency: "EUR", Status: "paid"},
		{Gross: 700, Net: 700, Currency: "EUR", Status: "paid"},
	} {
		if err := model.Create(ctx, &payment); err != nil {
			t.Fatal(err)
		}
	}

	payloads := sent(t, queued, "stats-payment")
	if len(payloads) != 2 {
		t.Fatalf("got %v", payloads)
	}
	if payloads[0]["visitor_hash"] != "never-tracked" || payloads[0]["subscription_interval"] != nil {
		t.Errorf("got %v", payloads[0])
	}
	if _, ok := payloads[1]["visitor_hash"]; ok {
		t.Errorf("got %v", payloads[1])
	}
	if _, ok := payloads[1]["stats_user_id"]; ok {
		t.Errorf("got %v", payloads[1])
	}
}

func TestAPaymentIsTrackedOnceItsConditionPasses(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	payment := Payment{Gross: 500, Net: 500, Currency: "EUR", Status: "pending"}
	if err := model.Create(ctx, &payment); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, ctx, &payment, db.Values{"gross": 600})
	mustUpdate(t, ctx, &payment, db.Values{"status": "paid"})

	payloads := sent(t, queued, "stats-payment")
	if len(payloads) != 1 || payloads[0]["gross"] != float64(600) {
		t.Fatalf("got %v", payloads)
	}
}

func TestCustomEventsAndPropertiesOfUsersAreTracked(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	simplestats.TrackCustomEvent(ctx, "order-1", "order_shipped", simplestats.User(&user))
	simplestats.TrackCustomProperties(ctx, map[string]any{"plan": "pro"}, simplestats.User(user))

	event := sent(t, queued, "stats-custom-event")[0]
	if event["id"] != "order-1" || event["name"] != "order_shipped" || event["stats_user_id"] != float64(user.ID) ||
		event["stats_user_time"] != simplestats.FormatTime(user.CreatedAt) {
		t.Errorf("got %v", event)
	}
	if _, ok := event["visitor_hash"]; ok {
		t.Errorf("got %v", event)
	}

	properties := sent(t, queued, "stats-custom-properties")[0]
	if !reflect.DeepEqual(properties["properties"], map[string]any{"plan": "pro"}) || properties["stats_user_id"] != float64(user.ID) {
		t.Errorf("got %v", properties)
	}
}

func TestCustomEventsAndPropertiesOfNeverTrackedVisitorsAreSkipped(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	simplestats.TrackCustomEvent(ctx, "1", "clicked", simplestats.Visitor{Hash: "unknown"})
	simplestats.TrackCustomProperties(ctx, map[string]any{"plan": "pro"}, simplestats.Visitor{Hash: "unknown"})

	queued.AssertNothingPushed()
}

func TestVisitorPropertiesAreResolvedWithTheRegisteredResolver(t *testing.T) {
	client := trackingApp(t,
		withOptions(simplestats.ResolveVisitorProperties(func(r *web.Request) (map[string]any, error) {
			variant := "A"
			if r.Header.Get("X-Beta") != "" {
				variant = "B"
			}

			return map[string]any{"ab_test": variant}, nil
		})),
		withRoutes(func(route *routing.Router) { route.Get("/", text("ok")) }),
		withEnv(map[string]string{"SIMPLESTATS_TRACKING_STORAGE": "cache"}),
	)
	queued := queuetest.New(client)

	client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		WithHeader("X-Beta", "1").Get("/").AssertOK()

	visitors := sent(t, queued, "stats-visitor")
	if len(visitors) != 1 || !reflect.DeepEqual(visitors[0]["properties"], map[string]any{"ab_test": "B"}) {
		t.Fatalf("got %v", visitors)
	}
}

func TestNothingIsTrackedWhileDisabled(t *testing.T) {
	client := trackingApp(t, withEnv(map[string]string{"SIMPLESTATS_ENABLED": "false"}))
	queued := queuetest.New(client)
	dispatched := eventtest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	simplestats.TrackLogin(ctx, &user)

	queued.AssertNothingPushed()
	dispatched.AssertNotDispatched[simplestats.UserTracked]()
}

func TestTheVisitorIsQueuedBeforeARegistrationOfTheSameRequest(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	dispatched := eventtest.New(client, eventtest.Only(simplestats.VisitorTracked{}))

	browse(client, "/register")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor", "stats-user"}) {
		t.Fatalf("got %v", got)
	}
	if sent(t, queued, "stats-user")[0]["visitor_hash"] != sent(t, queued, "stats-visitor")[0]["visitor_hash"] {
		t.Fatal("the registration must reference the visitor")
	}
	dispatched.AssertDispatchedTimes[simplestats.VisitorTracked](1)
}

func TestNoVisitorIsSentForAnErrorResponse(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)

	browse(client, "/failing")

	queued.AssertNothingPushed()
}

func TestTheVisitorOfAnErrorResponseThatTrackedARegistrationIsKept(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)

	browse(client, "/register-failing")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor", "stats-user"}) {
		t.Fatalf("got %v", got)
	}
}

func TestTrackingNeverFailsTheApplicationsTransaction(t *testing.T) {
	client := trackingApp(t, withListeners(laravel.Listen(func(context.Context, simplestats.CustomEventTracked) error {
		return errors.New("the application's listener failed")
	})))
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	err := db.Transaction(ctx, func(ctx context.Context) error {
		simplestats.TrackCustomEvent(ctx, "order-1", "order_shipped", simplestats.User(&user))

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := len(sent(t, queued, "stats-custom-event")); got != 1 {
		t.Fatalf("got %d custom events, want 1", got)
	}
}

func TestNothingIsSentForARolledBackTransaction(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)
	ctx := client.Context()

	user := createUser(t, ctx, "taylor@laravel.com", true)
	err := db.Transaction(ctx, func(ctx context.Context) error {
		simplestats.TrackCustomEvent(ctx, "order-1", "order_shipped", simplestats.User(&user))

		return errors.New("rolled back")
	})
	if err == nil {
		t.Fatal("the transaction must fail")
	}

	if got := len(sent(t, queued, "stats-custom-event")); got != 0 {
		t.Fatalf("got %d custom events, want 0", got)
	}
}

func TestASessionLoginIsTrackedOnceAfterItsVisitor(t *testing.T) {
	client := trackingApp(t)
	queued := queuetest.New(client)

	browse(client, "/login")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor", "stats-user", "stats-login"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessionLoginsAreTrackedWithoutTheTrackingMiddlewareInTheWebGroup(t *testing.T) {
	client := trackingApp(t, withEnv(map[string]string{"SIMPLESTATS_MIDDLEWARE_GROUPS": "api"}))
	queued := queuetest.New(client)

	browse(client, "/login")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-user", "stats-login"}) {
		t.Fatalf("got %v", got)
	}
}

func TestTrackingLeavesTheRequestPathAlsoOnTheSyncQueue(t *testing.T) {
	var api *httpclienttest.Fake
	client := trackingApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "sync"}), withRoutes(func(route *routing.Router) {
		route.Get("/register", func(r *web.Request) *web.Response {
			createUser(t, r, "taylor@laravel.com", true)

			return web.HTML("sent during the request: " + strconv.Itoa(len(api.Sent())))
		})
	}))
	api = httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{}))

	client.WithIP("8.8.8.8").WithHeader("User-Agent", chrome).WithHeader("Sec-Fetch-Mode", "navigate").
		Get("/register").AssertSee("sent during the request: 0")

	var urls []string
	for _, req := range api.Sent() {
		urls = append(urls, req.URL)
	}
	want := []string{"https://simplestats.test/api/v1/stats-visitor", "https://simplestats.test/api/v1/stats-user"}
	if !reflect.DeepEqual(urls, want) {
		t.Fatalf("got %v, want %v", urls, want)
	}
}

func checkoutRoutes(fail bool) func(route *routing.Router) {
	return func(route *routing.Router) {
		route.Get("/checkout", func(r *web.Request) *web.Response {
			visitor, _ := simplestats.CurrentVisitor(r)
			_ = db.Transaction(r, func(ctx context.Context) error {
				simplestats.TrackCustomEvent(ctx, "order-1", "checkout_started", visitor)
				if fail {
					return errors.New("rolled back")
				}

				return nil
			})

			return web.HTML("ok")
		})
	}
}

func TestTheVisitorOfAnEventInARolledBackTransactionIsStillSent(t *testing.T) {
	client := trackingApp(t, withRoutes(checkoutRoutes(true)))
	queued := queuetest.New(client)

	browse(client, "/checkout")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor"}) {
		t.Fatalf("got %v", got)
	}
}

func TestTheVisitorOfAnEventInACommittedTransactionIsSentFirst(t *testing.T) {
	client := trackingApp(t, withRoutes(checkoutRoutes(false)))
	queued := queuetest.New(client)

	browse(client, "/checkout")

	if got := endpoints(queued); !reflect.DeepEqual(got, []string{"stats-visitor", "stats-custom-event"}) {
		t.Fatalf("got %v", got)
	}
}

type PanickingPayment struct {
	ID          int64
	UserID      *int64
	VisitorHash *string
	Gross       int64
	Net         int64
	Currency    string
	Status      string
	Plan        *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (PanickingPayment) TableName() string { return "payments" }

func (*PanickingPayment) TrackingPerson(context.Context) (simplestats.Person, error) {
	return nil, nil
}
func (*PanickingPayment) TrackingGross() int64     { panic("the gross amount is broken") }
func (*PanickingPayment) TrackingNet() int64       { return 0 }
func (*PanickingPayment) TrackingCurrency() string { return "EUR" }

func TestAPanickingModelMethodNeverBreaksTheApplicationsWrite(t *testing.T) {
	client := newApp(t, withOptions(simplestats.TrackPayments[PanickingPayment]()))
	queued := queuetest.New(client)
	ctx := client.Context()

	payment := PanickingPayment{Gross: 100, Currency: "EUR", Status: "paid"}
	if err := model.Create(ctx, &payment); err != nil {
		t.Fatal(err)
	}

	if _, err := model.Find[PanickingPayment](ctx, payment.ID); err != nil {
		t.Fatalf("the payment must be stored: %v", err)
	}
	queued.AssertNothingPushed()
}
