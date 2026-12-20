package cgv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEvidenceIsRecordedOncePerRepeatingFailure(t *testing.T) {
	operation := "test." + t.Name()
	cause := fmt.Errorf("%w: seat confirmation button not found", ErrUIContractChanged)
	start := time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)
	if !uiEvidenceDue(operation, cause, start) {
		t.Fatal("first failure was not recorded")
	}
	if uiEvidenceDue(operation, cause, start.Add(uiEvidenceRepeatInterval-time.Second)) {
		t.Fatal("the same failure was recorded again within the repeat interval")
	}
	if !uiEvidenceDue(operation, errors.New("seat A7 is no longer selectable"), start.Add(time.Second)) {
		t.Fatal("a different failure was suppressed")
	}
	if !uiEvidenceDue(operation, cause, start.Add(uiEvidenceRepeatInterval)) {
		t.Fatal("the failure was not recorded again after the repeat interval")
	}
}

func TestEvidenceScreenshotsKeepOnlyTheNewest(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{
		"20261220T010000.000-open.png", "20261220T010500.000-open.png",
		"20261220T011000.000-open.png", "notes.txt",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pruneEvidenceScreenshots(directory, 2)
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{"20261220T010500.000-open.png", "20261220T011000.000-open.png", "notes.txt"}
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("remaining files = %v, want %v", names, want)
	}
}

func TestEvidenceListsControlsWithoutTheSeatButtons(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.page.SetContent(cgvSeatPage + `<div style="visibility:hidden"><button>선택완료</button></div>
		<button disabled>0원 결제하기</button>`); err != nil {
		t.Fatal(err)
	}
	evidence, err := root.readUIEvidence()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(evidence.Buttons), "[3 선택 ~선택완료]"; got != want {
		t.Fatalf("buttons = %s, want %s (seats left out, hidden control marked)", got, want)
	}
	if got, want := fmt.Sprint(evidence.Disabled), "[0원 결제하기]"; got != want {
		t.Fatalf("disabled buttons = %s, want %s", got, want)
	}
	if evidence.Seats != 6 {
		t.Fatalf("seat buttons = %d, want the 6 in the seat map and its miniature", evidence.Seats)
	}
}
