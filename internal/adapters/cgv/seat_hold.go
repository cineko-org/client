package cgv

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/mxschmitt/playwright-go"
)

const (
	// seatHoldPath is the request CGV sends when chosen seats are confirmed.
	// It holds the seats for the account until payment or until CGV lets the
	// hold lapse.
	seatHoldPath            = "/api/v1/content/seatTemp/seatTempPrmp"
	seatHoldResponseTimeout = 4 * time.Second
)

// seatHoldResponse is CGV's answer to a hold request.
type seatHoldResponse struct {
	httpStatus int
	// challenged is set when CGV asked for a security check instead.
	challenged bool
	// code and message come from CGV's response envelope. known is false when
	// the body was not such an envelope.
	known   bool
	code    string
	message string
}

// noteSeatHoldRequest records that the page sent the hold request. CGV asks
// for the price first, so a press can also end without one.
func (adapter *Adapter) noteSeatHoldRequest(request playwright.Request) {
	parsed, err := url.Parse(request.URL())
	if err != nil || parsed.Path != seatHoldPath {
		return
	}
	adapter.seatHoldMu.Lock()
	adapter.seatHoldSentAt = time.Now()
	adapter.seatHoldMu.Unlock()
}

func (adapter *Adapter) seatHoldSent() time.Time {
	adapter.seatHoldMu.Lock()
	defer adapter.seatHoldMu.Unlock()
	return adapter.seatHoldSentAt
}

func (adapter *Adapter) captureSeatHoldResponse(response playwright.Response) {
	if response == nil {
		return
	}
	parsed, err := url.Parse(response.URL())
	if err != nil || parsed.Path != seatHoldPath {
		return
	}
	captured := seatHoldResponse{httpStatus: response.Status(), challenged: challengedResponse(response)}
	go func() {
		if body, err := response.Body(); err == nil {
			captured.known, captured.code, captured.message = seatHoldEnvelope(body)
		}
		adapter.seatHoldMu.Lock()
		adapter.seatHoldResponses = append(adapter.seatHoldResponses, captured)
		adapter.seatHoldMu.Unlock()
	}()
}

func seatHoldEnvelope(body []byte) (known bool, code, message string) {
	var envelope struct {
		StatusCode    json.RawMessage `json:"statusCode"`
		StatusMessage string          `json:"statusMessage"`
	}
	if json.Unmarshal(body, &envelope) != nil || len(envelope.StatusCode) == 0 {
		return false, "", ""
	}
	return true, strings.Trim(string(envelope.StatusCode), `" `), strings.TrimSpace(envelope.StatusMessage)
}

func (adapter *Adapter) resetSeatHoldResponses() {
	adapter.seatHoldMu.Lock()
	adapter.seatHoldResponses = nil
	adapter.seatHoldSentAt = time.Time{}
	adapter.seatHoldMu.Unlock()
}

// awaitSeatHoldResponse returns CGV's answer to the hold request that the
// confirmation press started, or false when none arrived in time. An alert
// raised before the request went out means that CGV will not send one, and its
// text is returned. Once the request is out only its answer counts: giving up
// earlier could leave seats held that nobody pays for.
func (adapter *Adapter) awaitSeatHoldResponse() (response seatHoldResponse, answered bool, alert string) {
	deadline := time.Now().Add(seatHoldResponseTimeout)
	for {
		adapter.seatHoldMu.Lock()
		count := len(adapter.seatHoldResponses)
		var latest seatHoldResponse
		if count > 0 {
			latest = adapter.seatHoldResponses[count-1]
		}
		adapter.seatHoldMu.Unlock()
		if count > 0 {
			return latest, true, ""
		}
		if adapter.seatHoldSent().IsZero() {
			if text := adapter.seatAlertText(); text != "" && adapter.seatHoldSent().IsZero() {
				return seatHoldResponse{}, false, text
			}
		}
		if !time.Now().Before(deadline) || adapter.wait(seatPagePollInterval) != nil {
			return seatHoldResponse{}, false, ""
		}
	}
}
