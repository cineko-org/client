package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cineko-org/client/internal/application"
)

func serveOpenings(t *testing.T, handler http.HandlerFunc, method, body string) (*httptest.ResponseRecorder, application.OpeningReport) {
	t.Helper()
	request := httptest.NewRequestWithContext(context.Background(), method, "/api/openings", strings.NewReader(body))
	response := httptest.NewRecorder()
	handler(response, request)
	var report application.OpeningReport
	if response.Code == http.StatusOK {
		if response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("content type = %q", response.Header().Get("Content-Type"))
		}
		if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
	}
	return response, report
}

func TestOpeningsServesTheReportAsJSON(t *testing.T) {
	t.Parallel()
	if _, report := serveOpenings(t, (&Server{}).openings, http.MethodGet, ""); report.Theaters == nil || report.SurveyTheaterIDs == nil {
		t.Fatalf("report without a recorder = %+v, want empty lists", report)
	}
	served := application.OpeningReport{SurveyTheaterIDs: []string{"t"}, Theaters: []application.TheaterOpenings{{TheaterID: "t", OpeningCount: 2}}}
	server := &Server{openingReport: func() application.OpeningReport { return served }}
	if _, report := serveOpenings(t, server.openings, http.MethodGet, ""); len(report.Theaters) != 1 || report.Theaters[0].OpeningCount != 2 {
		t.Fatalf("report = %+v", report)
	}
}

func TestUpdatingTheSurveyKeepsTheListAndServesTheReport(t *testing.T) {
	t.Parallel()
	var kept []string
	server := &Server{
		ids:           &webAtomicIDs{},
		openingReport: func() application.OpeningReport { return application.OpeningReport{SurveyTheaterIDs: kept} },
		setSurveyTheaters: func(_ context.Context, theaterIDs []string) error {
			switch {
			case slices.Contains(theaterIDs, "unknown"):
				return fmt.Errorf("%w: unknown", application.ErrInvalidSurvey)
			case slices.Contains(theaterIDs, "broken"):
				return errors.New("disk full")
			}
			kept = theaterIDs
			return nil
		},
	}
	response, report := serveOpenings(t, server.updateOpeningSurvey, http.MethodPut, `{"theaterIds":["a","b"]}`)
	if response.Code != http.StatusOK || !slices.Equal(report.SurveyTheaterIDs, []string{"a", "b"}) {
		t.Fatalf("status = %d, report = %+v", response.Code, report)
	}
	for body, status := range map[string]int{
		`{"theaterIds":["unknown"]}`: http.StatusBadRequest,
		`{"theaterIds":["broken"]}`:  http.StatusInternalServerError,
		`{"theaterIds":null}`:        http.StatusBadRequest,
		`{"theaters":[]}`:            http.StatusBadRequest,
		`not json`:                   http.StatusBadRequest,
	} {
		if response, _ := serveOpenings(t, server.updateOpeningSurvey, http.MethodPut, body); response.Code != status {
			t.Fatalf("%s: status = %d, want %d", body, response.Code, status)
		}
	}
	if response, _ := serveOpenings(t, (&Server{ids: &webAtomicIDs{}}).updateOpeningSurvey, http.MethodPut, `{"theaterIds":[]}`); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status without a recorder = %d", response.Code)
	}
}
