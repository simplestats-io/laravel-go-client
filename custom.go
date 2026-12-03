package simplestats

import (
	"context"

	"go.laravel.com/date"
)

// TrackCustomEvent tracks a custom event of a user or visitor (laravel-client
// trackCustomEvent), such as TrackCustomEvent(r, "order-1", "order_shipped",
// simplestats.User(&user)). id makes the event unique, so a retry never counts it twice.
// Events of a visitor the middleware never tracked are skipped: the API could never attribute
// them.
func TrackCustomEvent(ctx context.Context, id, name string, person Person) {
	c, ok := lookup(ctx)
	if !ok || person == nil {
		return
	}

	safely(ctx, func() { c.trackCustomEvent(ctx, id, name, person) })
}

func (c *Client) trackCustomEvent(ctx context.Context, id, name string, person Person) {
	if !person.known(ctx) {
		return
	}

	payload := map[string]any{
		"id":   id,
		"name": limit(name, maxValueLength),
		"time": FormatTime(date.Now(ctx)),
	}
	person.attribute(ctx, payload)

	c.send(ctx, endpointCustomEvent, payload, CustomEventTracked{Payload: payload})
}

// TrackCustomProperties tracks custom properties of a user or visitor (laravel-client
// trackCustomProperties), such as {"plan": "pro"}. Each name keeps one current value per
// person, values should be scalars. Properties of a visitor are also kept with its
// attribution, so a registration later in the visit inherits them. Properties of a visitor the
// middleware never tracked are skipped.
func TrackCustomProperties(ctx context.Context, properties map[string]any, person Person) {
	c, ok := lookup(ctx)
	if !ok || person == nil {
		return
	}

	safely(ctx, func() { c.trackCustomProperties(ctx, properties, person) })
}

func (c *Client) trackCustomProperties(ctx context.Context, properties map[string]any, person Person) {
	copied := limitProperties(properties)
	if len(copied) == 0 || !person.known(ctx) {
		return
	}

	if visitor, ok := person.(Visitor); ok {
		c.storeProperties(ctx, visitor.Hash, copied)
	}

	payload := map[string]any{
		"properties": copied,
		"time":       FormatTime(date.Now(ctx)),
	}
	person.attribute(ctx, payload)

	c.send(ctx, endpointCustomProperties, payload, CustomPropertiesTracked{Payload: payload})
}
