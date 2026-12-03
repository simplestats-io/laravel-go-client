package simplestats

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"

	laravel "go.laravel.com"
	"go.laravel.com/model"
)

// userTracking is what TrackUsers registered for the application's user model.
type userTracking struct {
	listeners []laravel.Listener
	// find loads a user by the id the session guard stored.
	find func(ctx context.Context, id string) (any, bool, error)
}

// TrackUsers tracks every created U (the application's user model, such as models.User) as a
// registration, attributed to the visitor of the current request, and the session logins of U:
//
//	simplestats.TrackUsers[models.User]()
//
// The model needs no methods: its key is the id SimpleStats knows the user by and its CreatedAt
// field the registration time. These optional methods change that, with value or pointer
// receivers:
//
//	TrackingID() any                  the id (default: the model's key)
//	TrackingTime() time.Time          when the user registered (default: CreatedAt, else now)
//	PassesTrackingCondition() bool    whether the user may be tracked yet (default: true)
//	WatchTrackingFields() []string    the columns the condition depends on (default: none)
//	TrackingProperties(ctx context.Context) (map[string]any, error)
//	                                  custom properties sent with the registration
//
// A user created while PassesTrackingCondition is false is tracked by the update that changes
// one of the WatchTrackingFields columns and makes it pass, and its logins are skipped until
// then. Only such updates track a user, so other updates never track it twice.
func TrackUsers[U any]() Option {
	return func(c *Client) {
		if err := checkKey[U](); err != nil {
			c.optionErrors = append(c.optionErrors, fmt.Errorf("simplestats: TrackUsers: %w", err))
		}

		c.users = &userTracking{
			listeners: []laravel.Listener{
				laravel.Listen(func(ctx context.Context, e model.Created[U]) error {
					safely(ctx, func() { c.userCreated(ctx, &e.Model) })

					return nil
				}),
				laravel.Listen(func(ctx context.Context, e model.Updated[U]) error {
					safely(ctx, func() {
						c.userUpdated(ctx, &e.Model, func(column string) bool {
							_, changed := e.Changed(column)

							return changed
						})
					})

					return nil
				}),
			},
			find: findUser[U],
		}
	}
}

// findUser loads the user the session guard stored as id. found is false for an id that is no
// key of U or a user that no longer exists.
func findUser[U any](ctx context.Context, id string) (user any, found bool, err error) {
	var key any = id

	if field, err := model.KeyField(reflect.TypeFor[U]()); err == nil {
		switch indirectType(field.Type).Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			number, err := strconv.ParseInt(id, 10, 64)
			if err != nil {
				return nil, false, nil
			}
			key = number
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			number, err := strconv.ParseUint(id, 10, 64)
			if err != nil {
				return nil, false, nil
			}
			key = number
		}
	}

	loaded, err := model.Find[U](ctx, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	return &loaded, true, nil
}

func indirectType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return t
}

// Listener errors would fail the application's model.Create, so the listeners never return
// one: tracking errors are reported.
func (c *Client) userCreated(ctx context.Context, user any) {
	if passesCondition(user) {
		c.trackUser(ctx, user, false)
	}
}

func (c *Client) userUpdated(ctx context.Context, user any, changed func(column string) bool) {
	if !conditionChanged(user, changed) || !passesCondition(user) {
		return
	}

	// The condition passed within the user's own session (the verification link opened while
	// logged in): its login was skipped while the condition failed, so count one now. When it
	// passed before the login (an SSO user created verified), the login itself is tracked, so
	// adding one here would count it twice.
	addLogin := sessionUser(ctx) != "" && sessionUser(ctx) == keyString(primaryKey(user))

	c.trackUser(ctx, user, addLogin)
}

// trackUser tracks the registration of user (laravel-client trackUser), attributed to the
// visitor of the current request.
func (c *Client) trackUser(ctx context.Context, user any, addLogin bool) {
	hash := currentVisitorHash(ctx)
	data, _ := c.trackingDataOf(ctx, hash)

	properties := map[string]any{}
	maps.Copy(properties, data.Properties)
	if resolver, ok := user.(propertiesResolver); ok {
		resolved, err := callResolver(func() (map[string]any, error) { return resolver.TrackingProperties(ctx) })
		if err != nil {
			report(ctx, err)
		} else {
			// Resolved user properties win over inherited visitor properties on name conflicts.
			maps.Copy(properties, resolved)
		}
	}

	id := modelKey(user)
	if id == nil {
		report(ctx, errors.New("the user has no id (TrackingID or the model key returned nil)"))

		return
	}

	payload := map[string]any{
		"id":             id,
		"ip":             nullable(data.IP),
		"user_agent":     nullable(data.UserAgent),
		"track_referer":  nullable(data.Referer),
		"track_source":   nullable(data.Source),
		"track_medium":   nullable(data.Medium),
		"track_campaign": nullable(data.Campaign),
		"track_term":     nullable(data.Term),
		"track_content":  nullable(data.Content),
		"page_entry":     nullable(data.Page),
		"add_login":      addLogin,
		"visitor_hash":   nullable(hash),
		"time":           FormatTime(modelTime(ctx, user)),
		"properties":     limitProperties(properties),
	}

	c.send(ctx, endpointUser, payload, UserTracked{Payload: payload})
}
