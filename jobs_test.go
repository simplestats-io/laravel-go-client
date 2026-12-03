package simplestats_test

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"go.laravel.com/httpclienttest"
	"go.laravel.com/queuetest"

	simplestats "github.com/simplestats-io/laravel-go-client"
)

func visitorJob() simplestats.SendAPIRequest {
	return simplestats.SendAPIRequest{Endpoint: "stats-visitor", Payload: []byte(`{"visitor_hash":"abc","id":12345678901234567890}`)}
}

func TestTheJobPostsThePayloadWithTheToken(t *testing.T) {
	client := newApp(t)
	api := httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{}))

	client.Attempt(visitorJob()).AssertSucceeded()

	api.AssertSent(func(req *httpclienttest.Request) bool {
		return req.Method == http.MethodPost &&
			req.URL == "https://simplestats.test/api/v1/stats-visitor" &&
			req.HasHeader("Authorization", "Bearer test-token") &&
			req.HasHeader("Accept", "application/json") &&
			req.Header.Get("X-SimpleStats-Client-Version") == simplestats.Version &&
			// Large ids keep every digit.
			string(req.Body) == `{"visitor_hash":"abc","id":12345678901234567890}`
	})
}

func TestRequestsTheAPIRejectsAreDropped(t *testing.T) {
	client := newApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(422))

	client.Attempt(visitorJob()).AssertDeleted()
}

func TestRateLimitsServerErrorsAndUnreachableAPIsAreRetriedWithBackoff(t *testing.T) {
	cases := []struct {
		answer  httpclienttest.Answer
		attempt int
		wait    time.Duration
	}{
		{httpclienttest.Status(429), 1, 5 * time.Second},
		{httpclienttest.Status(503), 3, time.Minute},
		{httpclienttest.FailedConnection(), 9, 24 * time.Hour},
	}

	for _, c := range cases {
		client := newApp(t)
		httpclienttest.New(client).Respond("simplestats.test/*", c.answer)

		client.Attempt(visitorJob(), queuetest.Number(c.attempt)).AssertReleasedAfter(c.wait)
	}
}

func TestTheJobGivesUpAfterTheLastTry(t *testing.T) {
	client := newApp(t)
	httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.Status(500))

	client.Attempt(visitorJob(), queuetest.Number(15)).AssertDeleted()
}

func TestRequestsAreQueuedOnTheConfiguredQueue(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"SIMPLESTATS_QUEUE": "stats"}))
	queued := queuetest.New(client)

	user := User{Email: "taylor@laravel.com", Verified: true}
	simplestats.TrackLogin(client.Context(), &user)

	queued.AssertPushed(func(job queuetest.Job[simplestats.SendAPIRequest]) bool {
		return job.Job.Endpoint == "stats-login" && job.Queue == "stats"
	})
}

func TestNothingIsQueuedWithoutAToken(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"SIMPLESTATS_API_TOKEN": ""}))
	queued := queuetest.New(client)

	user := User{Email: "taylor@laravel.com", Verified: true}
	simplestats.TrackLogin(client.Context(), &user)

	queued.AssertNothingPushed()
}

func TestJobsRunOnTheSyncQueue(t *testing.T) {
	client := newApp(t, withEnv(map[string]string{"QUEUE_CONNECTION": "sync"}))
	api := httpclienttest.New(client).Respond("simplestats.test/*", httpclienttest.JSON(map[string]any{}))

	user := User{ID: 7, Email: "taylor@laravel.com", Verified: true, CreatedAt: time.Date(2026, 12, 1, 19, 30, 0, 0, time.UTC)}
	simplestats.TrackLogin(client.Context(), user)

	api.AssertSent(func(req *httpclienttest.Request) bool {
		data := req.Data()

		return req.URL == "https://simplestats.test/api/v1/stats-login" &&
			reflect.DeepEqual(data["stats_user_id"], float64(7)) &&
			data["stats_user_time"] == "2026-12-01 19:30:00 +00:00"
	})
}
