package webui

import (
	"context"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
)

// BookingLook tells an automation factory what a booking tab is opened for,
// so that it can choose among the seat pages it keeps open.
type BookingLook struct {
	Showtime *catalogpb.Showtime
	// Urgent marks a showtime that just freed seats or was just opened.
	Urgent bool
}

type (
	bookingLookKey struct{}
	urgentLookKey  struct{}
)

// WithUrgentLook marks an execution whose showtime cannot wait for its turn.
func WithUrgentLook(ctx context.Context) context.Context {
	return context.WithValue(ctx, urgentLookKey{}, true)
}

func UrgentLook(ctx context.Context) bool {
	urgent, _ := ctx.Value(urgentLookKey{}).(bool)
	return urgent
}

func withBookingLook(ctx context.Context, look BookingLook) context.Context {
	return context.WithValue(ctx, bookingLookKey{}, look)
}

// BookingLookFrom returns what the tab is opened for; the zero value when the
// caller did not say.
func BookingLookFrom(ctx context.Context) BookingLook {
	look, _ := ctx.Value(bookingLookKey{}).(BookingLook)
	return look
}
