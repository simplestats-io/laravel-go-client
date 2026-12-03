package simplestats_test

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	simplestats "github.com/simplestats-io/laravel-go-client"
)

func TestTheDefaultsAreThoseOfTheLaravelClient(t *testing.T) {
	cfg := simplestats.DefaultConfig()

	want := simplestats.Config{
		Enabled:          true,
		Except:           []string{"telescope*", "horizon*", "pulse*", "admin*"},
		APIURL:           "https://simplestats.io/api/v1/",
		Queue:            "default",
		MiddlewareGroups: []string{"web"},
		TrackingStorage:  simplestats.SessionStorage,
		Beacon:           simplestats.BeaconConfig{Path: "assets/v"},
		PageViews:        simplestats.PageViewsConfig{Enabled: true},
		TrackingCodes: map[string][]string{
			"source":   {"utm_source", "ref"},
			"medium":   {"utm_medium", "adGroup", "adGroupId"},
			"campaign": {"utm_campaign"},
			"term":     {"utm_term"},
			"content":  {"utm_content"},
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("got %#v", cfg)
	}
}

func TestTheSettingsAreReadFromTheEnvironment(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{
		"SIMPLESTATS_ENABLED":           "false",
		"SIMPLESTATS_EXCEPT":            "dashboard*, settings*",
		"SIMPLESTATS_OWN_DOMAINS":       "my-app.com, www.my-app.com",
		"SIMPLESTATS_BLOCKED_IPS":       "10.0.0.0/8",
		"SIMPLESTATS_QUEUE":             "stats",
		"SIMPLESTATS_LOG_ERRORS":        "true",
		"SIMPLESTATS_MIDDLEWARE_GROUPS": "web,api",
		"SIMPLESTATS_TRACKING_STORAGE":  "cache",
		"SIMPLESTATS_BEACON_ENABLED":    "true",
		"SIMPLESTATS_BEACON_PATH":       "x/y",
		"SIMPLESTATS_PAGE_VIEWS":        "false",
	}))
	cfg := simplestats.From(client.Context()).Config()

	if cfg.Enabled || cfg.Queue != "stats" || !cfg.LogErrors || cfg.TrackingStorage != simplestats.CacheStorage ||
		!cfg.Beacon.Enabled || cfg.Beacon.Path != "x/y" || cfg.PageViews.Enabled || cfg.APIToken != "test-token" ||
		cfg.APIURL != "https://simplestats.test/api/v1/" {
		t.Fatalf("got %v", cfg)
	}
	for name, got := range map[string][]string{
		"except":  cfg.Except,
		"domains": cfg.OwnDomains,
		"blocked": cfg.BlockedIPs,
		"groups":  cfg.MiddlewareGroups,
	} {
		want := map[string][]string{
			"except":  {"dashboard*", "settings*"},
			"domains": {"my-app.com", "www.my-app.com"},
			"blocked": {"10.0.0.0/8"},
			"groups":  {"web", "api"},
		}[name]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}

func TestTheApplicationCanChangeTheSettingsInCode(t *testing.T) {
	client := newApp(t, withOptions(simplestats.Configure(func(cfg *simplestats.Config) {
		cfg.OwnDomains = append(cfg.OwnDomains, "www.my-app.com")
		cfg.TrackingCodes["source"] = append(cfg.TrackingCodes["source"], "via")
	})))
	cfg := simplestats.From(client.Context()).Config()

	if !reflect.DeepEqual(cfg.OwnDomains, []string{"www.my-app.com"}) || cfg.TrackingCodes["source"][2] != "via" {
		t.Fatalf("got %v", cfg)
	}
}

func TestTheAPITokenIsNeverPrinted(t *testing.T) {
	cfg := simplestats.DefaultConfig()
	cfg.APIToken = "secret-project-token"

	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("config", "simplestats", cfg)

	for _, printed := range []string{fmt.Sprint(cfg), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), logged.String()} {
		if strings.Contains(printed, "secret-project-token") || !strings.Contains(printed, "[redacted]") {
			t.Errorf("got %s", printed)
		}
		if !strings.Contains(printed, "default") {
			t.Errorf("the other settings are missing: %s", printed)
		}
	}
}

func TestInvalidSettingsStopTheApplication(t *testing.T) {
	cases := map[string]map[string]string{
		"isn't a tracking storage": {"SIMPLESTATS_TRACKING_STORAGE": "file"},
		"unknown middleware group": {"SIMPLESTATS_MIDDLEWARE_GROUPS": "web,admin"},
		"SIMPLESTATS_ENABLED":      {"SIMPLESTATS_ENABLED": "maybe"},
	}

	for want, vars := range cases {
		_, err := laravel.New(laravel.Options{
			Config:   laraveltest.Config(),
			Env:      config.NewEnv(vars),
			Packages: []laravel.Package{simplestats.New()},
		})

		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want an error about %s", vars, err, want)
		}
	}
}

func TestSubscriptionIntervalsKeepTheirWireValuesAndPeriods(t *testing.T) {
	for interval, months := range map[simplestats.SubscriptionInterval]int{simplestats.Month: 1, simplestats.Quarter: 3, simplestats.Year: 12} {
		if interval.Months() != months {
			t.Errorf("%s: got %d months", interval, interval.Months())
		}
	}
	if string(simplestats.Quarter) != "quarter" {
		t.Errorf("got %q", simplestats.Quarter)
	}

	cases := []struct {
		unit  string
		count int
		want  simplestats.SubscriptionInterval
		ok    bool
	}{
		{"month", 1, simplestats.Month, true},
		{"months", 3, simplestats.Quarter, true},
		{"month", 12, simplestats.Year, true},
		{"Year", 1, simplestats.Year, true},
		{"week", 1, "", false},
		{"month", 6, "", false},
		{"year", 2, "", false},
		{"", 1, "", false},
	}
	for _, c := range cases {
		if got, ok := simplestats.IntervalFromBillingCycle(c.unit, c.count); got != c.want || ok != c.ok {
			t.Errorf("%s x %d: got %q, %v", c.unit, c.count, got, ok)
		}
	}
}

type KeylessPayment struct {
	Reference string
}

func (*KeylessPayment) TrackingPerson(context.Context) (simplestats.Person, error) { return nil, nil }
func (*KeylessPayment) TrackingGross() int64                                       { return 0 }
func (*KeylessPayment) TrackingNet() int64                                         { return 0 }
func (*KeylessPayment) TrackingCurrency() string                                   { return "EUR" }

type StructKeyUser struct {
	ID struct{ Region, Number string }
}

type TrackingIDUser struct {
	Reference string
}

func (u *TrackingIDUser) TrackingID() any { return u.Reference }

func TestModelsWithoutAUsableKeyStopTheApplication(t *testing.T) {
	cases := map[string]simplestats.Option{
		"TrackPayments": simplestats.TrackPayments[KeylessPayment](),
		"TrackUsers":    simplestats.TrackUsers[StructKeyUser](),
	}

	for want, option := range cases {
		_, err := laravel.New(laravel.Options{
			Config:   laraveltest.Config(),
			Env:      config.NewEnv(nil),
			Packages: []laravel.Package{simplestats.New(option)},
		})

		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "TrackingID") {
			t.Errorf("%s: got %v", want, err)
		}
	}

	_, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(nil),
		Packages: []laravel.Package{simplestats.New(simplestats.TrackUsers[TrackingIDUser]())},
	})
	if err != nil && strings.Contains(err.Error(), "simplestats") {
		t.Errorf("a model with TrackingID needs no key: %v", err)
	}
}

func TestPrintingTheClientNeverShowsTheToken(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"SIMPLESTATS_API_TOKEN": "secret-project-token"}))
	c := simplestats.From(client.Context())

	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("client", "simplestats", c)

	for _, printed := range []string{fmt.Sprint(c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), logged.String()} {
		if strings.Contains(printed, "secret-project-token") || !strings.Contains(printed, "[redacted]") {
			t.Errorf("got %s", printed)
		}
	}
}
