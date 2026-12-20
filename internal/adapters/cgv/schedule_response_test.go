package cgv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/domain"
)

func TestProviderHTTPErrorClassifiesProtectionResponses(t *testing.T) {
	if err := providerHTTPError(403); !errors.Is(err, ErrProviderAccessBlocked) {
		t.Fatalf("403 = %v", err)
	}
	if err := providerHTTPError(429); !errors.Is(err, ErrProviderThrottled) {
		t.Fatalf("429 = %v", err)
	}
	if err := providerHTTPError(503); errors.Is(err, ErrProviderAccessBlocked) ||
		errors.Is(err, ErrProviderThrottled) {
		t.Fatalf("503 misclassified = %v", err)
	}
}

func TestProviderResponsePathRejectsRemovedLegacyEndpoint(t *testing.T) {
	if path, ok := providerResponsePath("https://www.cgv.co.kr/cnm/atkt/searchMovScnInfo"); ok {
		t.Fatalf("removed endpoint accepted as %q", path)
	}
	if path, ok := providerResponsePath("https://www.cgv.co.kr/api/v1/booking/searchMovScnInfo"); !ok || path != scheduleResponsePath {
		t.Fatalf("current endpoint rejected as %q, %t", path, ok)
	}
}

func TestParseScheduleResponseKeepsProviderTupleWhenDisplayChanges(t *testing.T) {
	rows, err := parseScheduleResponse([]byte(`{
		"statusCode":0,
		"data":[
			{"siteNo":"0056","movNo":"00001234","movNm":"첫 표시명","scnsNo":"0007","scnsNm":"IMAX관","scnYmd":"20260820","scnSseq":"0003","scnsrtTm":"2130","scnendTm":"2350","frSeatCnt":"2","stcnt":"624"},
			{"siteNo":"0056","movNo":"00001234","movNm":"바뀐 표시명","scnsNo":"0007","scnsNm":"IMAX관","scnYmd":"20260820","scnSseq":"0004","scnsrtTm":"2130","scnendTm":"2350","frSeatCnt":"2","stcnt":"624"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Sequence == rows[1].Sequence {
		t.Fatalf("provider sequence was not preserved: %#v", rows)
	}
	theater := domain.Theater{ID: "theater", Name: "용산아이파크몰"}
	first, err := scheduleEntryFromProviderRow(rows[0], theater)
	if err != nil {
		t.Fatal(err)
	}
	second, err := scheduleEntryFromProviderRow(rows[1], theater)
	if err != nil {
		t.Fatal(err)
	}
	if first.Showtime.SourceKey == second.Showtime.SourceKey || first.Showtime.ID == second.Showtime.ID {
		t.Fatalf("same-time showtimes collapsed: first=%#v second=%#v", first.Showtime, second.Showtime)
	}
	if first.Showtime.MovieID != second.Showtime.MovieID {
		t.Fatalf("display rename changed movie identity: %q != %q", first.Showtime.MovieID, second.Showtime.MovieID)
	}
	if first.Showtime.Movie != "첫 표시명" || second.Showtime.Movie != "바뀐 표시명" {
		t.Fatalf("display snapshots were not retained: %#v %#v", first.Showtime, second.Showtime)
	}
}

func TestParseScheduleResponseRejectsMissingProviderTupleField(t *testing.T) {
	for _, field := range []string{"siteNo", "movNo", "scnsNo", "scnYmd", "scnSseq"} {
		t.Run(field, func(t *testing.T) {
			row := map[string]any{
				"siteNo": "0056", "movNo": "00001234", "scnsNo": "0007", "scnYmd": "20260820",
				"scnSseq": "0003", "scnsrtTm": "2130", "scnendTm": "2350",
			}
			delete(row, field)
			data, err := json.Marshal(map[string]any{"statusCode": 0, "data": []any{row}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseScheduleResponse(data); err == nil {
				t.Fatalf("accepted response without %s", field)
			}
		})
	}
}

const scheduleRowFormat = `{"siteNo":%q,"movNo":"00001234","movNm":"표시명","scnsNo":"0007","scnsNm":"IMAX관","scnYmd":%q,"scnSseq":%q,"scnsrtTm":"2130","scnendTm":"2350","frSeatCnt":"2","stcnt":"624"}`

// scheduleCapture is a schedule response as the page hook stores it. The
// request names site and date, and the body lists rows of "date/sequence".
func scheduleCapture(site, date string, rows ...string) capturedProviderResponse {
	encoded := make([]string, 0, len(rows))
	for _, row := range rows {
		rowDate, sequence, _ := strings.Cut(row, "/")
		encoded = append(encoded, fmt.Sprintf(scheduleRowFormat, "0056", rowDate, sequence))
	}
	return capturedProviderResponse{
		path: scheduleResponsePath, status: 200, site: site, date: date,
		body: []byte(`{"statusCode":0,"data":[` + strings.Join(encoded, ",") + `]}`),
	}
}

func rowSequences(rows []providerScheduleRow) string {
	sequences := make([]string, 0, len(rows))
	for _, row := range rows {
		sequences = append(sequences, row.Sequence)
	}
	return strings.Join(sequences, ",")
}

func TestAwaitScheduleRowsWaitsForAResponseStillInFlight(t *testing.T) {
	adapter := &Adapter{ctx: context.Background()}
	go func() {
		time.Sleep(3 * showtimePollInterval)
		adapter.scheduleResponseMu.Lock()
		adapter.providerResponses = append(adapter.providerResponses, scheduleCapture("0056", "2026-08-20", "20260820/0003"))
		adapter.scheduleResponseMu.Unlock()
	}()
	rows, err := adapter.awaitScheduleRows("0056", "2026-08-20")
	if err != nil {
		t.Fatalf("awaitScheduleRows() error = %v", err)
	}
	if rowSequences(rows) != "0003" {
		t.Fatalf("rows = %#v, want the late response", rows)
	}
}

func TestAwaitScheduleRowsStopsWhenTheBrowserIsClosing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	adapter := &Adapter{ctx: ctx}
	if _, err := adapter.awaitScheduleRows("0056", "2026-08-20"); !errors.Is(err, context.Canceled) {
		t.Fatalf("awaitScheduleRows() error = %v, want context.Canceled", err)
	}
}

// CGV sends no schedule request when the chosen date is the one the page
// already shows, so the schedule it loaded with the page has to stay readable.
func TestScheduleRowsAreReadByTheaterAndDateNotByArrivalOrder(t *testing.T) {
	adapter := &Adapter{ctx: context.Background()}
	adapter.providerResponses = []capturedProviderResponse{
		scheduleCapture("0056", "2026-08-20", "20260820/0001"), // loaded with the page
		scheduleCapture("0056", "2026-08-21", "20260821/0002"), // another date was chosen
		scheduleCapture("0056", "2026-08-20", "20260820/0003"), // the first date again, refreshed
		scheduleCapture("0013", "2026-08-22", "20260822/0004"), // another theater's page
		scheduleCapture("", "", "20260823/0005", "20260823/0005", "20260824/0006"),
	}
	for name, test := range map[string]struct{ site, date, want string }{
		"date still showing from page load": {"0056", "2026-08-21", "0002"},
		"newest answer for a date wins":     {"0056", "2026-08-20", "0003"},
		"request without a date, by rows":   {"0056", "2026-08-23", "0005"},
		"any theater":                       {"", "2026-08-24", "0006"},
	} {
		t.Run(name, func(t *testing.T) {
			rows, err := adapter.captureScheduleRows(test.site, test.date)
			if err != nil || rowSequences(rows) != test.want {
				t.Fatalf("rows = %q, %v; want %q", rowSequences(rows), err, test.want)
			}
		})
	}
	for name, test := range map[string]struct{ site, date string }{
		"date CGV never answered for": {"0056", "2026-08-25"},
		"schedule of another theater": {"0056", "2026-08-22"},
		"rows from a different site":  {"0099", "2026-08-20"},
	} {
		t.Run(name, func(t *testing.T) {
			if rows, err := adapter.captureScheduleRows(test.site, test.date); !errors.Is(err, errScheduleResponseMissing) {
				t.Fatalf("rows = %q, %v; want no schedule", rowSequences(rows), err)
			}
		})
	}
	adapter.resetScheduleResponses()
	if _, err := adapter.captureScheduleRows("0056", "2026-08-20"); !errors.Is(err, errScheduleResponseMissing) {
		t.Fatalf("after leaving the page error = %v, want no schedule", err)
	}
}

func TestScheduleRowsReportAFailedOrMalformedAnswer(t *testing.T) {
	adapter := &Adapter{ctx: context.Background()}
	adapter.providerResponses = []capturedProviderResponse{
		{path: scheduleResponsePath, status: 429, date: "2026-08-20", err: providerHTTPError(429)},
		{path: scheduleResponsePath, status: 200, date: "2026-08-21", body: []byte(`{"statusCode":-1001}`)},
	}
	if _, err := adapter.captureScheduleRows("0056", "2026-08-20"); !errors.Is(err, ErrProviderThrottled) {
		t.Fatalf("throttled answer error = %v", err)
	}
	if _, err := adapter.captureScheduleRows("0056", "2026-08-21"); !errors.Is(err, ErrAuthenticationRequired) {
		t.Fatalf("logged-out answer error = %v", err)
	}
}

func TestScheduleRequestScope(t *testing.T) {
	const base = "https://www.cgv.co.kr/api/v1/booking/searchMovScnInfo?"
	for name, test := range map[string]struct {
		query, site, date string
		whole             bool
	}{
		"schedule page":             {"coCd=A420&siteNo=0013&scnYmd=20261220", "0013", "2026-12-20", true},
		"request without a date":    {"siteNo=0013", "0013", "", true},
		"seat page, one auditorium": {"siteNo=0013&scnYmd=20261220&scnsNo=018&scnSseq=6", "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			site, date, whole := scheduleRequestScope(base + test.query)
			if site != test.site || date != test.date || whole != test.whole {
				t.Fatalf("scope = %q, %q, %t; want %q, %q, %t", site, date, whole, test.site, test.date, test.whole)
			}
		})
	}
	if site, date, whole := scheduleRequestScope("https://www.cgv.co.kr/%zz"); site != "" || date != "" || !whole {
		t.Fatalf("unreadable URL scope = %q, %q, %t", site, date, whole)
	}
}
