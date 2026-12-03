package simplestats

// Events dispatched right before a tracking request is queued, carrying the exact payload sent
// to the API. Listen to them to mirror the tracking elsewhere, such as in your logs:
//
//	laravel.Listen(func(ctx context.Context, e simplestats.PaymentTracked) error {
//		slog.InfoContext(ctx, "Payment sent to SimpleStats", "payload", e.Payload)
//		return nil
//	})
//
// A listener error is reported and never stops the tracking.

// VisitorTracked is dispatched for a visitor (stats-visitor).
type VisitorTracked struct {
	Payload map[string]any
}

// UserTracked is dispatched for a registration (stats-user).
type UserTracked struct {
	Payload map[string]any
}

// LoginTracked is dispatched for a login (stats-login).
type LoginTracked struct {
	Payload map[string]any
}

// PaymentTracked is dispatched for a payment (stats-payment).
type PaymentTracked struct {
	Payload map[string]any
}

// CustomEventTracked is dispatched for a custom event (stats-custom-event).
type CustomEventTracked struct {
	Payload map[string]any
}

// CustomPropertiesTracked is dispatched for custom properties (stats-custom-properties).
type CustomPropertiesTracked struct {
	Payload map[string]any
}
