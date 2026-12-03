package simplestats_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/queuetest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	simplestats "github.com/simplestats-io/laravel-go-client"
)

const (
	chrome = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36"
	safari = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Safari/605.1.15"
)

type User struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Verified  bool      `json:"verified"`
	Password  string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (u *User) PassesTrackingCondition() bool { return u.Verified }

func (u *User) WatchTrackingFields() []string { return []string{"verified"} }

func (u *User) TrackingProperties(context.Context) (map[string]any, error) {
	if len(u.Email) >= 6 && u.Email[:6] == "broken" {
		return nil, errors.New("resolver failed")
	}

	_, domain, _ := cut(u.Email, "@")

	return map[string]any{"domain": domain}, nil
}

func cut(s, sep string) (string, string, bool) {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}

	return s, "", false
}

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

func (p *Payment) TrackingSubscription() *simplestats.Subscription {
	if p.Plan == nil {
		return nil
	}

	return &simplestats.Subscription{Plan: *p.Plan, Interval: simplestats.Month}
}

func (p *Payment) PassesTrackingCondition() bool { return p.Status == "paid" }

func (p *Payment) WatchTrackingFields() []string { return []string{"status"} }

var migrations = []db.Migration{
	{Name: "0001_01_01_000000_create_users_table", Run: func(ctx context.Context) error {
		return schema.Create(ctx, "users", func(table *schema.Blueprint) {
			table.ID()
			table.String("email")
			table.Boolean("verified").Default(false)
			table.String("password").Default("")
			table.String("remember_token").Nullable()
			table.Timestamps()
		})
	}},
	{Name: "0001_01_01_000001_create_payments_table", Run: func(ctx context.Context) error {
		return schema.Create(ctx, "payments", func(table *schema.Blueprint) {
			table.ID()
			table.BigInteger("user_id").Nullable()
			table.String("visitor_hash").Nullable()
			table.BigInteger("gross")
			table.BigInteger("net")
			table.String("currency")
			table.String("status")
			table.String("plan").Nullable()
			table.Timestamps()
		})
	}},
}

type app struct {
	env        map[string]string
	options    []simplestats.Option
	routes     func(route *routing.Router)
	api        []string
	listener   []laravel.Listener
	middleware func(m *laravel.Middleware)
}

type setup func(a *app)

func withEnv(vars map[string]string) setup {
	return func(a *app) {
		for name, value := range vars {
			a.env[name] = value
		}
	}
}

func withOptions(options ...simplestats.Option) setup {
	return func(a *app) { a.options = append(a.options, options...) }
}

func withRoutes(routes func(route *routing.Router)) setup {
	return func(a *app) { a.routes = routes }
}

func withAPIRoute(path string) setup {
	return func(a *app) { a.api = append(a.api, path) }
}

func withAppMiddleware(change func(m *laravel.Middleware)) setup {
	return func(a *app) { a.middleware = change }
}

func withListeners(listeners ...laravel.Listener) setup {
	return func(a *app) { a.listener = append(a.listener, listeners...) }
}

// newApp builds a test application with the package installed, an API URL and token, and the
// users and payments tables.
func newApp(t testing.TB, setups ...setup) *laraveltest.Client {
	t.Helper()

	a := &app{env: map[string]string{
		"DATABASE_URL":          "sqlite::memory:",
		"APP_URL":               "https://my-app.test",
		"SIMPLESTATS_API_URL":   "https://simplestats.test/api/v1/",
		"SIMPLESTATS_API_TOKEN": "test-token",
		"CACHE_STORE":           "memory",
		"SESSION_DRIVER":        "memory",
	}}
	for _, s := range setups {
		s(a)
	}

	options := laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: migrations,
		Packages:   []laravel.Package{simplestats.New(a.options...)},
		Listeners:  a.listener,
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[User]{})
			if a.middleware != nil {
				a.middleware(m)
			}
		},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				if a.routes != nil {
					a.routes(route)
				}
			},
			API: func(route *routing.Router, _ *config.Config) {
				for _, path := range a.api {
					route.Get(path, func(*web.Request) *web.Response { return web.JSON(map[string]any{"ok": true}) })
				}
			},
		},
	}

	return laraveltest.New(t, options, laraveltest.Env(a.env), laraveltest.RefreshDatabase)
}

// sent decodes the payloads of the API requests queued for endpoint, in order.
func sent(t testing.TB, queued *queuetest.Fake, endpoint string) []map[string]any {
	t.Helper()

	var payloads []map[string]any
	for _, job := range queued.Pushed[simplestats.SendAPIRequest]() {
		if job.Job.Endpoint != endpoint {
			continue
		}

		var payload map[string]any
		if err := json.Unmarshal(job.Job.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, payload)
	}

	return payloads
}

func endpoints(queued *queuetest.Fake) []string {
	var list []string
	for _, job := range queued.Pushed[simplestats.SendAPIRequest]() {
		list = append(list, job.Job.Endpoint)
	}

	return list
}

func text(body string) func(*web.Request) *web.Response {
	return func(*web.Request) *web.Response { return web.HTML(body) }
}

func createModel[M any](ctx context.Context, m *M) error {
	return model.Create(ctx, m)
}
