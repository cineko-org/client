package application

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// openingBaselineVersion marks the layout of OpeningBaseline. A baseline of
// another version is set aside, as if none was kept.
const openingBaselineVersion = 1

// OpeningBaseline is what a run has seen of CGV's schedules, kept so that
// the next run tells the showtimes CGV opened while it was down from those
// it had already listed. Without it, the first read of each date after a
// restart only learns what is listed and dates nothing.
//
// The baseline is written as one snapshot taken under the recorder's lock,
// at most every openingBaselineInterval and on shutdown. Observe adds a
// read's showtimes to known in the same locked step that records the read,
// so every read a snapshot keeps comes with all the showtimes it listed. A
// snapshot that is older than the last read is older as a whole: its reads
// are earlier and its showtimes fewer, never a later read with showtimes
// missing. A showtime listed after the snapshot is then dated from the
// earlier read, which only widens its window, and a wide window falls to
// the precision rule. A lost or late write can therefore miss an opening
// but never invent one. The history is written only after a baseline of the
// same moment, so every opening the history keeps has its showtimes in the
// kept baseline and is not counted again after a restart.
type OpeningBaseline struct {
	Version int       `json:"version"`
	SavedAt time.Time `json:"savedAt,omitzero"`
	// Known lists the showtime IDs seen, by date.
	Known map[string][]string `json:"known,omitempty"`
	Reads []BaselineRead      `json:"reads,omitempty"`
	Scans []BaselineScan      `json:"scans,omitempty"`
}

// BaselineRead is the last full read of a theater date. A zero ReadAt marks
// a listed date that could not be read.
type BaselineRead struct {
	TheaterID string    `json:"theaterId"`
	Date      string    `json:"date"`
	ReadAt    time.Time `json:"readAt,omitzero"`
}

// BaselineScan is the last finished scan of a theater and movie.
type BaselineScan struct {
	TheaterID string    `json:"theaterId"`
	MovieNo   string    `json:"movieNo,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	Weekdays  []int32   `json:"weekdays,omitempty"`
	Listed    []string  `json:"listed,omitempty"`
}

// restore starts known, read and scans from the baseline of the run before.
func (openings *ShowtimeOpenings) restore(baseline OpeningBaseline) {
	if baseline.Version != openingBaselineVersion {
		return
	}
	for date, ids := range baseline.Known {
		for _, id := range ids {
			if id != "" {
				openings.known[id] = date
			}
		}
	}
	for _, read := range baseline.Reads {
		if read.TheaterID != "" && read.Date != "" {
			openings.read[read.TheaterID+"\x00"+read.Date] = read.ReadAt
		}
	}
	for _, kept := range baseline.Scans {
		scan := ScheduleScan{
			TheaterID: kept.TheaterID, MovieNo: kept.MovieNo, StartedAt: kept.StartedAt,
			Weekdays: slices.Clone(kept.Weekdays), Listed: slices.Clone(kept.Listed),
		}
		if scan.TheaterID != "" {
			openings.scans[scan.key()] = scan
		}
	}
}

// baseline returns a copy of known, read and scans to keep. A scan that
// started more than openingPrecision before now is left out: whatever it
// missed is seen later than that and would not count.
func (openings *ShowtimeOpenings) baseline(now time.Time) OpeningBaseline {
	baseline := OpeningBaseline{Version: openingBaselineVersion, SavedAt: now, Known: map[string][]string{}}
	for id, date := range openings.known {
		baseline.Known[date] = append(baseline.Known[date], id)
	}
	for _, ids := range baseline.Known {
		slices.Sort(ids)
	}
	for key, readAt := range openings.read {
		separator := strings.LastIndexByte(key, 0)
		baseline.Reads = append(baseline.Reads, BaselineRead{TheaterID: key[:separator], Date: key[separator+1:], ReadAt: readAt})
	}
	slices.SortFunc(baseline.Reads, func(a, b BaselineRead) int {
		return cmp.Or(strings.Compare(a.TheaterID, b.TheaterID), strings.Compare(a.Date, b.Date))
	})
	oldest := now.Add(-openingPrecision)
	for _, scan := range openings.scans {
		if scan.StartedAt.Before(oldest) {
			continue
		}
		baseline.Scans = append(baseline.Scans, BaselineScan{
			TheaterID: scan.TheaterID, MovieNo: scan.MovieNo, StartedAt: scan.StartedAt,
			Weekdays: slices.Clone(scan.Weekdays), Listed: slices.Clone(scan.Listed),
		})
	}
	slices.SortFunc(baseline.Scans, func(a, b BaselineScan) int {
		return cmp.Or(strings.Compare(a.TheaterID, b.TheaterID), strings.Compare(a.MovieNo, b.MovieNo))
	})
	return baseline
}

// writeBaseline writes the baseline. A write that fails is tried again
// after openingBaselineInterval, not on the next read.
func (openings *ShowtimeOpenings) writeBaseline(ctx context.Context) error {
	now := openings.now()
	openings.baselineWritten = now
	if err := openings.journal.PutOpeningBaseline(ctx, openings.baseline(now)); err != nil {
		return fmt.Errorf("save showtime opening baseline: %w", err)
	}
	openings.baselineChanged = false
	return nil
}

// writeBaselineWhenDue writes a changed baseline once openingBaselineInterval
// has passed since the last write.
func (openings *ShowtimeOpenings) writeBaselineWhenDue(ctx context.Context) error {
	if !openings.baselineChanged || openings.now().Sub(openings.baselineWritten) < openingBaselineInterval {
		return nil
	}
	return openings.writeBaseline(ctx)
}

// writeHistory writes the baseline and then the history, so the baseline
// kept is never older than the history kept. When the baseline cannot be
// written the history is not either: an opening it lost is missed after a
// restart rather than counted twice.
func (openings *ShowtimeOpenings) writeHistory(ctx context.Context, now time.Time) error {
	if err := openings.writeBaseline(ctx); err != nil {
		return err
	}
	return openings.journal.PutOpeningHistory(ctx, openings.retained(now))
}

// SaveBaseline writes the baseline if it changed since the last write. Call
// it on shutdown, once nothing else is observed.
func (openings *ShowtimeOpenings) SaveBaseline(ctx context.Context) error {
	openings.mu.Lock()
	defer openings.mu.Unlock()
	if !openings.loaded || !openings.baselineChanged {
		return nil
	}
	return openings.writeBaseline(ctx)
}
