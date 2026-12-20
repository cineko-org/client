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
	// code and message come from CGV's response envelope. known is false when
	// the body was not such an envelope.
	known   bool
	code    string
	message string
}

func (adapter *Adapter) captureSeatHoldResponse(response playwright.Response) {
	if response == nil {
		return
	}
	parsed, err := url.Parse(response.URL())
	if err != nil || parsed.Path != seatHoldPath {
		return
	}
	captured := seatHoldResponse{httpStatus: response.Status()}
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
	adapter.seatHoldMu.Unlock()
}

// awaitSeatHoldResponse returns CGV's answer to the hold request that the
// confirmation press started, or false when none arrived in time.
func (adapter *Adapter) awaitSeatHoldResponse() (seatHoldResponse, bool) {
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
			return latest, true
		}
		if !time.Now().Before(deadline) || adapter.wait(showtimePollInterval) != nil {
			return seatHoldResponse{}, false
		}
	}
}
