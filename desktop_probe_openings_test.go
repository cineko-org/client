package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/application"
	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
)

type openingJournalStub struct {
	putErr error
	puts   int
}

func (*openingJournalStub) LoadOpeningHistory(context.Context) (application.OpeningHistory, error) {
	return application.OpeningHistory{}, nil
}

func (*openingJournalStub) LoadOpeningBaseline(context.Context) (application.OpeningBaseline, error) {
	return application.OpeningBaseline{}, nil
}

func (*openingJournalStub) PutOpeningBaseline(context.Context, application.OpeningBaseline) error {
	return nil
}

func (journal *openingJournalStub) PutOpeningHistory(context.Context, application.OpeningHistory) error {
	journal.puts++
	return journal.putErr
}

func TestScheduleScanRecordsOpeningsWithoutFailingOnTheJournal(t *testing.T) {
	t.Parallel()
	year, month, day, complete := int32(2026), int32(12), int32(26), true
	showtime := func(id string) *observationpb.Capture {
		return observationpb.Capture_builder{
			TargetDate: commonpb.LocalDate_builder{Year: &year, Month: &month, Day: &day}.Build(), Complete: &complete,
			Showtimes: []*catalogpb.Showtime{catalogpb.Showtime_builder{Id: &id}.Build()},
		}.Build()
	}
	scan := application.ScheduleScan{TheaterID: "theater", StartedAt: time.Now()}
	(&embeddedProbe{}).recordOpenings(t.Context(), scan, []*observationpb.Capture{showtime("a")})

	journal := &openingJournalStub{putErr: errors.New("disk full")}
	openings := application.NewShowtimeOpenings(journal, time.Now)
	if err := openings.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	embedded := &embeddedProbe{openings: openings}
	embedded.recordOpenings(t.Context(), scan, []*observationpb.Capture{showtime("a"), showtime("b")})
	if journal.puts != 1 {
		t.Fatalf("journal writes = %d, want the scan to stop recording after the first failure", journal.puts)
	}
	journal.putErr = nil
	embedded.recordOpenings(t.Context(), scan, []*observationpb.Capture{showtime("c")})
	if journal.puts != 2 {
		t.Fatalf("journal writes = %d", journal.puts)
	}
}
