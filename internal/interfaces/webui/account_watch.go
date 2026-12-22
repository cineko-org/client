package webui

import (
	"context"
	"time"

	"github.com/cineko-org/client/internal/logging"
	clientpb "github.com/cineko-org/contracts/v3/gen/go/cineko/client"
)

const (
	// accountWatchInterval is how often the account state is looked at. A
	// look opens a browser only when a check is due.
	accountWatchInterval = 30 * time.Second
	// accountQuickRetryDelay precedes the second check after one that could
	// not finish, because one slow page is the usual reason.
	accountQuickRetryDelay = 30 * time.Second
	// accountRetryInterval spaces the checks after that.
	accountRetryInterval = 5 * time.Minute
	// loggedOutRecheckInterval spaces the checks of a logged-out account
	// while monitors wait for it.
	loggedOutRecheckInterval = 15 * time.Minute
	// loginReminderInterval is how often a person is told that the login is
	// still missing.
	loginReminderInterval = time.Hour
	// loginHeldAfter is how long a login has to hold before its next loss is
	// news. A login that comes and goes is reported as one that is missing.
	loginHeldAfter = 10 * time.Minute
	// unansweredAccountChecks is how many checks in a row may end in an
	// error before the login counts as lost.
	unansweredAccountChecks = 3
)

// watchAccount checks the account again while its login is not confirmed and
// keeps reminding the person. A confirmed login is not checked here: the
// booking browser notices when it is lost, and a failed check would close the
// showtimes that are being watched.
func (server *Server) watchAccount(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if server.accountCheckDue(ctx) {
				_, _ = server.checkAuthentication()
			}
			server.alertLoginLost(ctx)
		}
	}
}

func (server *Server) accountCheckDue(ctx context.Context) bool {
	if server.monitoringBlockReason != nil && server.monitoringBlockReason() != "" {
		return false
	}
	server.accountMu.RLock()
	failed, loggedOut := server.account.GetError() != nil, server.account.GetUnauthenticated() != nil
	failures, settledAt := server.accountFailures, server.accountSettledAt
	server.accountMu.RUnlock()
	elapsed := server.clock.Now().Sub(settledAt)
	switch {
	case failed && failures <= 1:
		return elapsed >= accountQuickRetryDelay
	case failed:
		return elapsed >= accountRetryInterval
	case loggedOut:
		return elapsed >= loggedOutRecheckInterval && server.HasActiveMonitors(ctx)
	default:
		return false
	}
}

// skipQuickAccountRetry leaves the next check to accountRetryInterval. The
// booking browser has already repeated its own login check by then.
func (server *Server) skipQuickAccountRetry() {
	server.accountMu.Lock()
	server.accountFailures = max(server.accountFailures, 2)
	server.accountMu.Unlock()
}

// NotifyBookingPreparationFailed takes the report of one look that CGV asked
// for a login. One page is no proof, so the account is checked at once while
// the other showtimes stay watched. A report within accountRetryInterval of
// the last one is left alone: looks that keep failing report again.
func (server *Server) NotifyBookingPreparationFailed(err error, authenticationFailure bool) {
	if err == nil || !authenticationFailure || server.monitoringBlockReason != nil && server.monitoringBlockReason() != "" {
		return
	}
	now := server.clock.Now()
	server.accountMu.Lock()
	doubted := server.account
	due := doubted.GetAuthenticated() != nil && now.Sub(server.loginDoubtedAt) >= accountRetryInterval
	if due {
		server.loginDoubtedAt = now
	}
	server.accountMu.Unlock()
	if due {
		go server.recheckLogin(doubted)
	}
}

// recheckLogin checks a login that a look doubted. Only a check that finds the
// account logged out changes the account state, and with it the demand for a
// booking browser. A state that somebody else has changed meanwhile is newer.
func (server *Server) recheckLogin(doubted *clientpb.WebUIAccountState) {
	authenticated, err := server.readLogin()
	fields := []any{"event", "account.login.rechecked", "scenario", "booking_monitoring", "authenticated", authenticated}
	if err != nil {
		fields = append(fields, "error", err.Error())
	}
	logging.Info(server.lifetimeContext(), "account.login.rechecked", fields...)
	server.accountMu.RLock()
	current := server.account == doubted
	server.accountMu.RUnlock()
	if current && err == nil && !authenticated {
		server.setAccountState(false, nil)
	}
}

// alertLoginLost tells the person that their monitors wait for a login, at
// first and then every loginReminderInterval.
func (server *Server) alertLoginLost(ctx context.Context) {
	server.accountMu.RLock()
	lost := server.account.GetUnauthenticated() != nil || server.account.GetError() != nil && server.accountFailures >= unansweredAccountChecks
	server.accountMu.RUnlock()
	if lost && server.HasActiveMonitors(ctx) {
		server.sendLoginLost()
	}
}

// sendLoginLost sends the notice unless the last one is still fresh.
func (server *Server) sendLoginLost() {
	now := server.clock.Now()
	server.accountMu.Lock()
	fresh := !server.loginLostAt.IsZero() && now.Sub(server.loginLostAt) < loginReminderInterval
	if !fresh {
		server.loginLostAt = now
	}
	server.accountMu.Unlock()
	if fresh {
		return
	}
	appLink, _ := server.remoteLinks()
	server.addEvent(appErrorEvent(server.userID, loginLostEventKind, loginLostMessage(appLink)))
}
