package eventhook

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

// deliveryError is a failed attempt. Its message names no URL, because
// webhook URLs are credentials.
type deliveryError struct {
	message string
	// temporary marks a failure that another attempt may not meet.
	temporary bool
	// retryAfter is how long the receiver asked to be left alone.
	retryAfter time.Duration
}

func (failure *deliveryError) Error() string { return failure.message }

func retryable(err error) bool {
	var failure *deliveryError
	return errors.As(err, &failure) && failure.temporary
}

func responseError(response *http.Response, now time.Time) error {
	return &deliveryError{
		message: fmt.Sprintf("webhook returned HTTP %d", response.StatusCode),
		temporary: response.StatusCode == http.StatusTooManyRequests ||
			response.StatusCode >= http.StatusInternalServerError,
		retryAfter: retryAfter(response.Header.Get("Retry-After"), now),
	}
}

// retryAfter reads the header as seconds, which Discord may send with a
// fraction, or as a date. Anything else asks for no wait.
func retryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds <= 0 || math.IsNaN(seconds) {
			return 0
		}
		return time.Duration(math.Min(seconds, time.Hour.Seconds()) * float64(time.Second))
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

// retry repeats a delivery that failed with err until it succeeds, fails for
// good, or runs out of attempts or time. It returns the last outcome.
func (dispatcher *Dispatcher) retry(target *clientpb.WebhookTarget, event *clientpb.AppEvent, deadline time.Time, err error) error {
	for _, delay := range dispatcher.retryDelays {
		var failure *deliveryError
		if !errors.As(err, &failure) || !failure.temporary {
			return err
		}
		delay = max(delay, failure.retryAfter)
		if delay >= time.Until(deadline) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-dispatcher.done:
			timer.Stop()
			return err
		case <-timer.C:
		}
		err = dispatcher.attempt(target, event, deadline)
	}
	return err
}
