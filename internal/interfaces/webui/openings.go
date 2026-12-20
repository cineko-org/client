package webui

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/cineko-org/client/internal/application"
	"github.com/cineko-org/client/internal/logging"
)

// maxSurveyRequestBytes bounds a survey theater list; a few ids fit easily.
const maxSurveyRequestBytes = 4 << 10

// openings serves when each auditorium has opened showtimes, as plain JSON
// like the logs: the report is the Client's own and crosses no contract.
func (server *Server) openings(writer http.ResponseWriter, request *http.Request) {
	server.writeOpeningReport(writer, request)
}

// updateOpeningSurvey replaces the theaters read in full for the opening
// statistics and answers with the report.
func (server *Server) updateOpeningSurvey(writer http.ResponseWriter, request *http.Request) {
	if server.setSurveyTheaters == nil {
		server.writeAPIError(writer, request, http.StatusServiceUnavailable, "survey_unavailable", "오픈 통계를 기록하지 않고 있어 수집 극장을 바꿀 수 없습니다.", true)
		return
	}
	var body struct {
		TheaterIDs []string `json:"theaterIds"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maxSurveyRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || body.TheaterIDs == nil {
		server.writeAPIError(writer, request, http.StatusBadRequest, "invalid_survey", "수집 극장 목록을 읽지 못했습니다.", false)
		return
	}
	if err := server.setSurveyTheaters(request.Context(), body.TheaterIDs); err != nil {
		if errors.Is(err, application.ErrInvalidSurvey) {
			server.writeAPIError(writer, request, http.StatusBadRequest, "invalid_survey", "수집 극장은 목록에 있는 극장으로 4곳까지 고를 수 있습니다.", false)
			return
		}
		logging.ErrorUnexpected(request.Context(), "operations.openings.survey.failed", "schedule_collection", "update_survey_theaters",
			"survey theaters saved", "save failed", err)
		server.writeAPIError(writer, request, http.StatusInternalServerError, "survey_failed", "수집 극장을 저장하지 못했습니다.", true)
		return
	}
	server.writeOpeningReport(writer, request)
}

func (server *Server) writeOpeningReport(writer http.ResponseWriter, request *http.Request) {
	report := application.OpeningReport{SurveyTheaterIDs: []string{}, Theaters: []application.TheaterOpenings{}}
	if server.openingReport != nil {
		report = server.openingReport()
	}
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(writer).Encode(report); err != nil {
		logging.ErrorUnexpected(request.Context(), "operations.openings.encode.failed", "operations", "encode_opening_report",
			"JSON response", "response encoding failed", err)
	}
}
