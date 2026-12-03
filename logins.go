package simplestats

import (
	"context"

	"go.laravel.com/date"
)

// TrackLogin tracks a login of user (a pointer to your user model, such as &user) with the IP
// and user agent of the visitor of the current request. Call it for logins the middleware can't see,
// such as an API token login; session logins are tracked automatically.
func TrackLogin(ctx context.Context, user any) {
	if c, ok := lookup(ctx); ok {
		safely(ctx, func() { c.trackLogin(ctx, user) })
	}
}

func (c *Client) trackLogin(ctx context.Context, user any) {
	data, _ := c.trackingDataOf(ctx, currentVisitorHash(ctx))

	payload := map[string]any{
		"stats_user_id":   modelKey(user),
		"stats_user_time": FormatTime(modelTime(ctx, user)),
		"ip":              nullable(data.IP),
		"user_agent":      nullable(data.UserAgent),
		"time":            FormatTime(date.Now(ctx)),
	}

	c.send(ctx, endpointLogin, payload, LoginTracked{Payload: payload})
}

// trackSessionLogin tracks the login of the session user with this id, when the application
// registered its user model with TrackUsers. Users whose condition fails are skipped, like
// laravel-client's UserLoginListener does.
func (c *Client) trackSessionLogin(ctx context.Context, id string) {
	if c.users == nil {
		return
	}

	user, found, err := c.users.find(ctx, id)
	if err != nil {
		report(ctx, err)

		return
	}

	if found {
		safely(ctx, func() {
			if passesCondition(user) {
				c.trackLogin(ctx, user)
			}
		})
	}
}
