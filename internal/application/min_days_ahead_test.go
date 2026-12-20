package application

import (
	"errors"
	"strings"
	"testing"
	"time"

	catalogpb "github.com/cineko-org/contracts/v3/gen/go/cineko/catalog"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
	commonpb "github.com/cineko-org/contracts/v3/gen/go/cineko/common"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// listedShowtime is a showtime CGV lists under date that starts at startsAt.
func listedShowtime(date *commonpb.LocalDate, startsAt time.Time) *catalogpb.Showtime {
	return catalogpb.Showtime_builder{
		Identity: catalogpb.ShowtimeIdentity_builder{
			Cgv: catalogpb.CgvShowtimeIdentity_builder{ScheduleDate: date}.Build(),
		}.Build(),
		StartsAt: timestamppb.New(startsAt), EndsAt: timestamppb.New(startsAt.Add(2 * time.Hour)),
	}.Build()
}

func localDate(year, month, day int32) *commonpb.LocalDate {
	return commonpb.LocalDate_builder{Year: &year, Month: &month, Day: &day}.Build()
}

func TestClaimedShowtimeSoonerThanTheDaysAheadIsRefused(t *testing.T) {
	t.Parallel()
	// 10:00 on Sunday 2026-12-20 in Korea.
	now := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	tonight := listedShowtime(localDate(2026, 12, 20), now.Add(11*time.Hour))
	tomorrow := listedShowtime(localDate(2026, 12, 21), now.Add(24*time.Hour))
	job := clientpb.Monitor_builder{}.Build()
	if err := validateClaimedSchedule(job, tonight, now); err != nil {
		t.Fatalf("a monitor without days ahead refused tonight: %v", err)
	}
	job.SetMinDaysAhead(1)
	if err := validateClaimedSchedule(job, tonight, now); err == nil || !strings.Contains(err.Error(), "days ahead") {
		t.Fatalf("one day ahead accepted tonight: %v", err)
	}
	if err := validateClaimedSchedule(job, tomorrow, now); err != nil {
		t.Fatalf("one day ahead refused tomorrow: %v", err)
	}
	if !ShowtimeFarEnoughAhead(job, tomorrow, now) || ShowtimeFarEnoughAhead(job, tonight, now) {
		t.Fatal("ShowtimeFarEnoughAhead disagrees with the claimed schedule check")
	}
}

func TestMonitorDaysAheadIsBounded(t *testing.T) {
	t.Parallel()
	for _, days := range []int32{-1, maxMinDaysAhead + 1} {
		monitor := monitorFixtureForTest("Movie", []string{"2026-08-25"})
		monitor.SetMinDaysAhead(days)
		if err := validateMonitorMessage(monitor); err == nil {
			t.Errorf("validateMonitorMessage accepted %d days ahead", days)
		}
	}
	monitor := monitorFixtureForTest("Movie", []string{"2026-08-25"})
	monitor.SetMinDaysAhead(maxMinDaysAhead)
	if err := validateMonitorMessage(monitor); err != nil {
		t.Fatalf("validateMonitorMessage refused %d days ahead: %v", maxMinDaysAhead, err)
	}
}

func TestMonitorServiceChangesDaysAheadWhileActive(t *testing.T) {
	now := time.Date(2026, time.August, 24, 10, 0, 0, 0, time.UTC)
	monitor := monitorFixtureForTest("Movie", []string{"2026-08-25"})
	setMonitorState(monitor, "running", "")
	repository := &monitorRepositoryFake{job: monitor, revision: 3}
	service := NewMonitorService(repository, newPresetRepositoryFake(), &sequenceIDs{}, fixedClock{now})
	updated := cloneMonitor(monitor)
	updated.SetMinDaysAhead(2)
	revision, commandID := int64(3), "change-days-ahead"
	request := clientpb.WebUIResourceMutation_builder{
		Mutation: commonpb.MutationIdentity_builder{CommandId: &commandID, ExpectedRevision: &revision}.Build(),
		Monitor:  updated,
	}.Build()
	resource, err := service.Update(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if resource.GetMonitor().GetMinDaysAhead() != 2 || resource.GetMonitor().GetState().GetRunning() == nil {
		t.Fatalf("active days-ahead result = %+v", resource.GetMonitor())
	}
	request.SetMonitor(cloneMonitor(repository.job))
	request.GetMonitor().SetMinDaysAhead(maxMinDaysAhead + 1)
	if _, err := service.Update(t.Context(), request); err == nil || errors.Is(err, ErrConflict) {
		t.Fatalf("active update accepted an out-of-range days ahead: %v", err)
	}
}
