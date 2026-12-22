package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	observationpb "github.com/cineko-org/contracts/v3/gen/go/cineko/observation"
)

func TestWatchingGoesOnWithoutHistory(t *testing.T) {
	t.Setenv("CINEKO_HISTORY_DATABASE_URL_FILE", filepath.Join(t.TempDir(), "missing"))
	recorder := openSeatHistory(context.Background())
	if recorder != nil {
		t.Fatal("a history opened without its database URL")
	}
	recordSchedule(recorder, &catalogpb.Theater{}, []*observationpb.Capture{{}})
	if seatRecorder(recorder) != nil {
		t.Fatal("seats are reported without a history")
	}
	if !clockTime(nil).Equal(time.Time{}) {
		t.Fatal("a clock that is not set is not zero")
	}
}
