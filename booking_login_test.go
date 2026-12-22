package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/adapters/cgv"
	"github.com/cineko-org/client/internal/booking"
)

func TestVerifyBookingLoginRepeatsACheckWithoutAnAnswerOnce(t *testing.T) {
	t.Parallel()
	broken := errors.New("browser closed")
	type answer struct {
		authenticated bool
		err           error
	}
	unanswered := answer{err: cgv.ErrAuthenticationUnverified}
	for name, test := range map[string]struct {
		answers   []answer
		want      error
		permanent bool
	}{
		"logged in":                 {answers: []answer{{authenticated: true}}},
		"logged out":                {answers: []answer{{}}, want: cgv.ErrAuthenticationRequired, permanent: true},
		"browser failure":           {answers: []answer{{err: broken}}, want: broken},
		"answered the second time":  {answers: []answer{unanswered, {authenticated: true}}},
		"logged out in the second":  {answers: []answer{unanswered, {}}, want: cgv.ErrAuthenticationRequired, permanent: true},
		"no answer the second time": {answers: []answer{unanswered, unanswered}, want: cgv.ErrAuthenticationUnverified, permanent: true},
	} {
		calls := 0
		err := verifyBookingLogin(t.Context(), func(context.Context) (bool, error) {
			calls++
			return test.answers[calls-1].authenticated, test.answers[calls-1].err
		}, time.Millisecond)
		if !errors.Is(err, test.want) || (test.want == nil) != (err == nil) || errors.Is(err, booking.ErrPermanent) != test.permanent || calls != len(test.answers) {
			t.Errorf("%s: error = %v after %d checks, want %v (permanent %t) after %d", name, err, calls, test.want, test.permanent, len(test.answers))
		}
	}
}

func TestVerifyBookingLoginStopsWaitingWithThePool(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	err := verifyBookingLogin(ctx, func(context.Context) (bool, error) {
		cancel()
		return false, cgv.ErrAuthenticationUnverified
	}, time.Hour)
	if !errors.Is(err, context.Canceled) || errors.Is(err, booking.ErrPermanent) {
		t.Fatalf("error = %v, want only the cancellation", err)
	}
}
