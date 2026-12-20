package webui

import (
	"net/url"
	"strings"
	"time"

	"github.com/cineko-org/probe/v2/networkcapture"
)

// withoutRefreshedRejections drops CGV API answers of 401 that the account
// check confirmed as a login afterwards. CGV answers the first calls of a
// fresh page with an expired token that way and refreshes the token itself
// within a second, so those answers are not failures. A 401 after the last
// confirmed login stays in the list.
func withoutRefreshedRejections(entries []networkcapture.Summary, confirmedAt time.Time) []networkcapture.Summary {
	if confirmedAt.IsZero() {
		return entries
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		if entry.Status == 401 && cgvAPIRequest(entry.URL) && entry.CompletedAt.Before(confirmedAt) {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func cgvAPIRequest(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return (host == "cgv.co.kr" || strings.HasSuffix(host, ".cgv.co.kr")) && strings.HasPrefix(parsed.Path, "/api/v1/")
}

// loginConfirmedAt is when the account check last found the account logged
// in, or zero when it did not.
func (server *Server) loginConfirmedAt() time.Time {
	server.accountMu.RLock()
	defer server.accountMu.RUnlock()
	if server.account.GetAuthenticated() == nil {
		return time.Time{}
	}
	return server.account.GetCheckedAt().AsTime()
}
