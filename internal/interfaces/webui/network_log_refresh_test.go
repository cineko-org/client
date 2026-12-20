package webui

import (
	"testing"
	"time"

	"github.com/cineko-org/probe/v2/networkcapture"
)

func TestWithoutRefreshedRejectionsDropsOnlyConfirmedCGVTokenRefreshes(t *testing.T) {
	confirmed := time.Date(2026, 12, 20, 8, 19, 3, 0, time.UTC)
	before := confirmed.Add(-time.Second)
	after := confirmed.Add(time.Minute)
	entries := []networkcapture.Summary{
		{ID: "refreshed", Status: 401, URL: "https://cgv.co.kr/api/v1/common/bznsCom/user/searchSubHeaderCnt?coCd=A420", CompletedAt: before},
		{ID: "subdomain", Status: 401, URL: "https://api.cgv.co.kr/api/v1/mypage/tkt", CompletedAt: before},
		{ID: "lost-login", Status: 401, URL: "https://cgv.co.kr/api/v1/mypage/tkt", CompletedAt: after},
		{ID: "not-api", Status: 401, URL: "https://cgv.co.kr/cnm/selectVisitorCnt", CompletedAt: before},
		{ID: "other-host", Status: 401, URL: "https://soxy.intra.io/api/v1/sessions", CompletedAt: before},
		{ID: "forbidden", Status: 403, URL: "https://cgv.co.kr/api/v1/mypage/tkt", CompletedAt: before},
		{ID: "unparsable", Status: 401, URL: "://bad", CompletedAt: before},
	}
	kept := withoutRefreshedRejections(entries, confirmed)
	ids := make([]string, 0, len(kept))
	for _, entry := range kept {
		ids = append(ids, entry.ID)
	}
	want := []string{"lost-login", "not-api", "other-host", "forbidden", "unparsable"}
	if len(ids) != len(want) {
		t.Fatalf("kept %v, want %v", ids, want)
	}
	for index := range want {
		if ids[index] != want[index] {
			t.Fatalf("kept %v, want %v", ids, want)
		}
	}
	if len(entries) != 7 || entries[0].ID != "refreshed" {
		t.Fatalf("input was modified: %v", entries)
	}
	if got := withoutRefreshedRejections(entries, time.Time{}); len(got) != len(entries) {
		t.Fatalf("without a confirmed login every entry stays, got %d", len(got))
	}
}

func TestLoginConfirmedAtFollowsTheAccountState(t *testing.T) {
	server := &Server{}
	if !server.loginConfirmedAt().IsZero() {
		t.Fatal("no account check yet must not confirm a login")
	}
	checked := time.Date(2026, 12, 20, 8, 19, 3, 0, time.UTC)
	server.account = accountStateMessage("unauthenticated", "", checked)
	if !server.loginConfirmedAt().IsZero() {
		t.Fatal("a logged-out account must not confirm a login")
	}
	server.account = accountStateMessage("authenticated", "", checked)
	if got := server.loginConfirmedAt(); !got.Equal(checked) {
		t.Fatalf("loginConfirmedAt = %v, want %v", got, checked)
	}
}
