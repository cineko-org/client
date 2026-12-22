package logging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenPersistentWritesClientLog(t *testing.T) {
	dataDir := t.TempDir()
	closeLog, err := OpenPersistent(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	Info(context.Background(), "persistent test", "event", "test.persistent")
	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	// #nosec G304 -- dataDir is an isolated test directory and the filename is fixed.
	contents, err := os.ReadFile(filepath.Join(dataDir, "client.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), `"event":"test.persistent"`) {
		t.Fatalf("persistent log = %s", contents)
	}
}

func TestFinishPersistentRunRecordsCleanupErrorBeforeClosing(t *testing.T) {
	dir := t.TempDir()
	_, closeLog, err := OpenPersistentJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("owned browser cleanup failed")
	if err := FinishPersistentRun(context.Background(), failure, closeLog); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "client.log")) // #nosec G304 -- Fixed filename in the owned test TempDir.
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "client.shutdown.failed") || !strings.Contains(string(body), failure.Error()) {
		t.Fatalf("missing terminal cause: %s", body)
	}
}

func TestPersistentJournalClearKeepsLoggerWritable(t *testing.T) {
	dataDir := t.TempDir()
	journal, closeLog, err := OpenPersistentJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeLog() }()
	Info(context.Background(), "before-clear", "event", "before-clear")
	if err := journal.Clear(); err != nil {
		t.Fatal(err)
	}
	Info(context.Background(), "after-clear", "event", "after-clear")
	contents, err := os.ReadFile(filepath.Join(dataDir, "client.log")) // #nosec G304 -- dataDir is an isolated test directory and the filename is fixed.
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "before-clear") || !strings.Contains(string(contents), "after-clear") {
		t.Fatalf("journal contents after clear = %s", contents)
	}
}

func TestPersistentJournalKeepsOnePreviousJournal(t *testing.T) {
	dataDir := t.TempDir()
	journal, closeLog, err := OpenPersistentJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeLog() }()
	path := filepath.Join(dataDir, "client.log")
	record := func(event string) []byte {
		return []byte(`{"level":"WARN","event":"` + event + `"}` + "\n")
	}
	journal.limit = int64(len(record("first"))) * 2
	for _, event := range []string{"first", "secnd", "third", "forth", "fifth"} {
		if _, err := journal.Write(record(event)); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := ReadSnapshot(path, Query{})
	if err != nil {
		t.Fatal(err)
	}
	events := make([]string, 0, len(snapshot.Entries))
	for _, entry := range snapshot.Entries {
		events = append(events, entry.Event)
	}
	if strings.Join(events, " ") != "fifth forth third" || snapshot.InvalidLines != 0 || snapshot.Truncated {
		t.Fatalf("events = %v, snapshot = %+v", events, snapshot)
	}
	if err := journal.Clear(); err != nil {
		t.Fatal(err)
	}
	if snapshot, err = ReadSnapshot(path, Query{}); err != nil || len(snapshot.Entries) != 0 {
		t.Fatalf("after clear: %+v, %v", snapshot.Entries, err)
	}
	if _, err := journal.Write(record("after")); err != nil {
		t.Fatal(err)
	}
}

func TestPersistentJournalCountsWhatItAlreadyHolds(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "client.log"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal, closeLog, err := OpenPersistentJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeLog() }()
	if journal.size != 10 {
		t.Fatalf("size = %d", journal.size)
	}
}

func TestPersistentJournalStaysWritableWhenItCannotRotate(t *testing.T) {
	dataDir := t.TempDir()
	journal, closeLog, err := OpenPersistentJournal(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeLog() }()
	// A directory in the way makes the rename fail.
	if err := os.MkdirAll(filepath.Join(dataDir, "client.log.1", "blocked"), 0o700); err != nil {
		t.Fatal(err)
	}
	journal.limit = 4
	for range 3 {
		if _, err := journal.Write([]byte("line\n")); err != nil {
			t.Fatal(err)
		}
	}
	contents, err := os.ReadFile(filepath.Join(dataDir, "client.log")) // #nosec G304 -- dataDir is an isolated test directory and the filename is fixed.
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "line\nline\nline\n" {
		t.Fatalf("journal = %q", contents)
	}
}
