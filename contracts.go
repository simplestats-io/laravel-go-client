package simplestats

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/model"
)

// The optional methods of user and payment models (see TrackUsers and TrackPayments). The model
// events hand the package a pointer to the model, so value and pointer receivers both work.
type (
	trackingIDer       interface{ TrackingID() any }
	trackingTimer      interface{ TrackingTime() time.Time }
	conditional        interface{ PassesTrackingCondition() bool }
	watcher            interface{ WatchTrackingFields() []string }
	propertiesResolver interface {
		TrackingProperties(ctx context.Context) (map[string]any, error)
	}
	subscriptionTracker interface{ TrackingSubscription() *Subscription }
)

// TrackablePayment is the application's payment model. Register it with TrackPayments; every
// created payment is then tracked. Amounts are in cents ($1 = 100).
type TrackablePayment interface {
	// TrackingPerson returns the user or visitor who paid: User(&user) attributes the payment to
	// the user's registration, Visitor{Hash: ...} to a visit (guest checkout). An error is
	// reported and the payment is tracked without attribution.
	TrackingPerson(ctx context.Context) (Person, error)
	// TrackingGross returns the gross amount in cents.
	TrackingGross() int64
	// TrackingNet returns the net amount in cents.
	TrackingNet() int64
	// TrackingCurrency returns the ISO-4217 currency code, such as EUR.
	TrackingCurrency() string
}

// Subscription is the subscription a recurring payment belongs to. A payment model returns it
// from an optional TrackingSubscription() *Subscription method; nil is a one-time payment.
type Subscription struct {
	// Plan is the plan's name, such as pro.
	Plan string
	// Interval is the billing interval.
	Interval SubscriptionInterval
}

// SubscriptionInterval is the billing interval of a subscription. The values are the wire format
// of the payment endpoint.
type SubscriptionInterval string

// The billing intervals the API knows.
const (
	Month   SubscriptionInterval = "month"
	Quarter SubscriptionInterval = "quarter"
	Year    SubscriptionInterval = "year"
)

// Months returns the length of one billing period in months, 0 for an unknown interval.
func (i SubscriptionInterval) Months() int {
	switch i {
	case Month:
		return 1
	case Quarter:
		return 3
	case Year:
		return 12
	}

	return 0
}

// IntervalFromBillingCycle maps a provider's billing cycle (month x 3, years x 1, ...) to an
// interval. Cycles without a matching interval (weekly, every six months, ...) return false, so
// the payment is tracked as a one-time payment.
func IntervalFromBillingCycle(unit string, count int) (SubscriptionInterval, bool) {
	var months int
	switch strings.TrimRight(strings.ToLower(unit), "s") {
	case "month":
		months = count
	case "year":
		months = count * 12
	default:
		return "", false
	}

	for _, interval := range []SubscriptionInterval{Month, Quarter, Year} {
		if interval.Months() == months {
			return interval, true
		}
	}

	return "", false
}

// Person is who a payment, custom event or custom properties belong to: a user (User) or an
// anonymous visitor (Visitor).
type Person interface {
	attribute(ctx context.Context, payload map[string]any)
	known(ctx context.Context) bool
}

// User returns the person of a user model. Pass a pointer, such as User(&user), so methods with
// pointer receivers (TrackingID, TrackingTime) are found.
func User(user any) Person {
	return userPerson{model: user}
}

type userPerson struct {
	model any
}

func (p userPerson) attribute(ctx context.Context, payload map[string]any) {
	payload["stats_user_id"] = modelKey(p.model)
	payload["stats_user_time"] = FormatTime(modelTime(ctx, p.model))
}

func (userPerson) known(context.Context) bool {
	return true
}

// Visitor is an anonymous visitor, identified by its visitor hash. CurrentVisitor returns the
// visitor of the current request.
type Visitor struct {
	Hash string
}

func (v Visitor) attribute(_ context.Context, payload map[string]any) {
	payload["visitor_hash"] = v.Hash
}

// A visitor the middleware never tracked (bot, blocked IP, excluded path) is unknown, so
// anything referencing its hash would only be dropped by the API.
func (v Visitor) known(ctx context.Context) bool {
	c, ok := lookup(ctx)

	return ok && c.isTracked(ctx, v.Hash)
}

// modelKey is the id SimpleStats knows a model by: TrackingID(), else the model's key as a
// number for integer keys and a string otherwise.
func modelKey(m any) any {
	if ider, ok := m.(trackingIDer); ok {
		return ider.TrackingID()
	}

	return primaryKey(m)
}

// primaryKey is the model's own key, the id the session guard stores on login.
func primaryKey(m any) any {
	value := indirect(reflect.ValueOf(m))
	if value.Kind() != reflect.Struct {
		return nil
	}

	field, err := model.KeyField(value.Type())
	if err != nil {
		return nil
	}

	return keyValue(value.FieldByIndex(field.Index))
}

func keyValue(value reflect.Value) any {
	value = indirect(value)
	if !value.IsValid() {
		return nil
	}

	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return value.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return value.Uint()
	case reflect.String:
		return value.String()
	}

	if stringer, ok := value.Interface().(fmt.Stringer); ok {
		return stringer.String()
	}

	return value.Interface()
}

// keyString is a model key as the session guard stores it.
func keyString(key any) string {
	if key == nil {
		return ""
	}

	return fmt.Sprint(key)
}

// modelTime is when a model was created: TrackingTime(), else its CreatedAt field, else now.
func modelTime(ctx context.Context, m any) time.Time {
	if timer, ok := m.(trackingTimer); ok {
		return timer.TrackingTime()
	}

	value := indirect(reflect.ValueOf(m))
	if value.Kind() == reflect.Struct {
		if field := indirect(value.FieldByName("CreatedAt")); field.IsValid() {
			if created, ok := field.Interface().(time.Time); ok && !created.IsZero() {
				return created
			}
		}
	}

	return date.Now(ctx)
}

func passesCondition(m any) bool {
	if condition, ok := m.(conditional); ok {
		return condition.PassesTrackingCondition()
	}

	return true
}

// conditionChanged reports whether an update changed a column the condition depends on.
func conditionChanged(m any, changed func(column string) bool) bool {
	w, ok := m.(watcher)
	if !ok {
		return false
	}

	for _, column := range w.WatchTrackingFields() {
		if changed(column) {
			return true
		}
	}

	return false
}

func indirect(value reflect.Value) reflect.Value {
	for value.IsValid() && (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) {
		if value.IsNil() {
			return reflect.Value{}
		}
		value = value.Elem()
	}

	return value
}

// checkKey fails for a model type SimpleStats can't identify: without TrackingID() any it needs
// a key field whose value is a number, a string or a fmt.Stringer, otherwise every request would
// carry a null or object id that the API rejects.
func checkKey[M any]() error {
	t := reflect.TypeFor[M]()
	if t.Implements(reflect.TypeFor[trackingIDer]()) || reflect.PointerTo(t).Implements(reflect.TypeFor[trackingIDer]()) {
		return nil
	}

	field, err := model.KeyField(t)
	if err != nil {
		return fmt.Errorf("%s has no usable key, add a TrackingID() any method: %w", t, err)
	}

	key := indirectType(field.Type)
	switch key.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.String:
		return nil
	}
	if key.Implements(reflect.TypeFor[fmt.Stringer]()) {
		return nil
	}

	return fmt.Errorf("the key %s of %s is no number, string or fmt.Stringer, add a TrackingID() any method", field.Type, t)
}
