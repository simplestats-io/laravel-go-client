package simplestats

import (
	"context"
	"errors"
	"fmt"

	laravel "go.laravel.com"
	"go.laravel.com/model"
)

// TrackPayments tracks every created P (the application's payment model, such as
// models.Payment) as a payment. *P must implement TrackablePayment:
//
//	simplestats.TrackPayments[models.Payment]()
//
// Like a user model, a payment model may implement TrackingID() any, TrackingTime() time.Time,
// PassesTrackingCondition() bool and WatchTrackingFields() []string (to wait for a completed
// status, for example), and TrackingSubscription() *Subscription for a recurring payment.
func TrackPayments[P any, PP interface {
	*P
	TrackablePayment
}]() Option {
	return func(c *Client) {
		if err := checkKey[P](); err != nil {
			c.optionErrors = append(c.optionErrors, fmt.Errorf("simplestats: TrackPayments: %w", err))
		}

		c.payments = []laravel.Listener{
			laravel.Listen(func(ctx context.Context, e model.Created[P]) error {
				safely(ctx, func() {
					payment := PP(&e.Model)
					if passesCondition(payment) {
						c.trackPayment(ctx, payment)
					}
				})

				return nil
			}),
			laravel.Listen(func(ctx context.Context, e model.Updated[P]) error {
				safely(ctx, func() {
					payment := PP(&e.Model)
					changed := func(column string) bool {
						_, ok := e.Changed(column)

						return ok
					}
					if conditionChanged(payment, changed) && passesCondition(payment) {
						c.trackPayment(ctx, payment)
					}
				})

				return nil
			}),
		}
	}
}

// trackPayment tracks payment (laravel-client trackPayment). Payments are never dropped on the
// client, also not for a visitor the middleware never tracked.
func (c *Client) trackPayment(ctx context.Context, payment TrackablePayment) {
	var subscription Subscription
	if tracker, ok := payment.(subscriptionTracker); ok {
		if s := tracker.TrackingSubscription(); s != nil {
			subscription = *s
		}
	}

	id := modelKey(payment)
	if id == nil {
		report(ctx, errors.New("the payment has no id (TrackingID or the model key returned nil)"))

		return
	}

	payload := map[string]any{
		"id":                    id,
		"gross":                 payment.TrackingGross(),
		"net":                   payment.TrackingNet(),
		"currency":              payment.TrackingCurrency(),
		"subscription_interval": nullable(string(subscription.Interval)),
		"subscription_plan":     nullable(limit(subscription.Plan, maxValueLength)),
		"time":                  FormatTime(modelTime(ctx, payment)),
	}

	person, err := trackingPerson(ctx, payment)
	switch {
	case err != nil:
		report(ctx, err)
	case person != nil:
		person.attribute(ctx, payload)
	}

	c.send(ctx, endpointPayment, payload, PaymentTracked{Payload: payload})
}

func trackingPerson(ctx context.Context, payment TrackablePayment) (person Person, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			person, err = nil, &panicError{value: recovered}
		}
	}()

	return payment.TrackingPerson(ctx)
}
