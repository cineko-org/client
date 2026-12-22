package cgv

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/domain"
	"github.com/mxschmitt/playwright-go"
)

// fakeCGV answers for cgv.co.kr inside the browser, so that no request leaves
// it. Its page does what CGV's does: the cinema page lists the showtimes of a
// date, the seat page lists those of its auditorium and asks for the seats of
// the pressed one, and going back returns to the cinema page.
type fakeCGV struct {
	mu       sync.Mutex
	loads    int
	asked    []string
	answers  map[string]fakeSeatAnswer
	dates    []string
	loadCode int
	// queue holds the cinema page back when it loads, and queuePress when a
	// showtime is pressed on it, as CGV's waiting line does.
	queue, queuePress time.Duration
	// holds answers the hold requests in order; further ones are accepted.
	holds []fakeHoldAnswer
}

// fakeHoldAnswer answers one hold request. seats, when set, is what the
// showtime's seat requests are answered with from then on.
type fakeHoldAnswer struct {
	status  int
	body    string
	showing string
	seats   fakeSeatAnswer
}

type fakeSeatAnswer struct {
	status  int
	headers map[string]string
	delay   time.Duration
	// free adds a free seat to A19, and taken is set once A19 is sold.
	free  string
	taken bool
}

const fakeCGVPage = `<!doctype html><meta charset="utf-8"><body><div id="root"></div><script>
const dates = [%s], clocks = {1: ['1000', '1252'], 2: ['1310', '1602'], 3: ['1620', '1912']};
const queued = async wait => {
	if (!wait) return;
	const screen = document.createElement('div');
	screen.id = 'NetFunnel_Loading_Popup';
	screen.innerHTML = '동시 접속량이 많아 대기중입니다. <span id="NetFunnel_Loading_Popup_Count">383</span>명 <b id="NetFunnel_timer">32초</b>';
	document.body.append(screen);
	await new Promise(done => setTimeout(done, wait));
	screen.style.display = 'none';
	screen.id += '_old';
};
const root = document.querySelector('#root'), label = clock => clock.slice(0, 2) + ':' + clock.slice(2);
let date = dates[0];
const days = '일월화수목금토';
const strip = () => dates.map(value => {
	const day = new Date(value.slice(0, 4), value.slice(4, 6) - 1, value.slice(6));
	return '<button onclick="pickDate(\'' + value + '\')">' + days[day.getDay()] + ' ' + day.getDate() + '</button>';
}).join('');
const cinema = rows => { root.innerHTML = '<button>서울(1)</button><button>용산아이파크몰</button>' + strip() +
	'<section>오디세이 IMAX관' + (rows || []).map(row => '<button onclick="openSeats(\'' + row.scnSseq + '\')">' +
	label(row.scnsrtTm) + '- ' + label(row.scnendTm) + ' 3/3석</button>').join('') + '</section>'; };
const pickDate = async value => {
	date = value;
	const answer = await fetch('/api/v1/booking/searchMovScnInfo?siteNo=0013&scnYmd=' + value);
	cinema((await answer.json()).data);
};
// Like CGV's page, this one keeps the party size, the pressed seats and the
// free seats apart and draws them on every change. New seats leave the party
// size alone; a change of showtime, the refresh button and a refused hold
// clear it. A second press on the chosen size takes it back.
let shownSequence = '', party = 0, free = [], pressed = [], paid = false;
const draw = () => {
	const shown = date.slice(0, 4) + '-' + date.slice(4, 6) + '-' + date.slice(6);
	root.innerHTML = '<main>오디세이 용산아이파크몰 IMAX관 ' + shown +
		Object.entries(clocks).filter(([key]) => key !== window.unlisted).map(([key, value]) => '<button aria-pressed="' + (key === shownSequence) +
			'" onclick="change(\'' + key + '\')">' + label(value[0]) + '~' + label(value[1]) + ' 3석/3석</button>').join('') +
		'<button aria-label="새로고침" onclick="clearChoice(); reload()">R</button>' +
		'<div role="group" aria-label="일반">' + [1, 2, 3].map(count =>
			'<button aria-pressed="' + (count === party) + '" onclick="pickParty(' + count + ')">' + count + '</button>').join('') + '</div>' +
		['A19', 'A22', 'B1'].map(seat => '<button data-seatlocno="1" aria-label="' + seat + '" class="' + (pressed.includes(seat) ? 'active' : '') +
			'" onclick="pickSeat(\'' + seat + '\')"' + (party && free.includes(seat) ? '' : ' disabled') + '>s</button>').join('') +
		'<button onclick="confirmSeats()"' + (party && pressed.length === party ? '' : ' disabled') + '>선택완료</button>' +
		'<button>' + (paid ? '15,000' : '0') + '원 결제하기</button></main>'; };
const clearChoice = () => { party = 0; pressed = []; draw(); };
const reload = async () => { free = await ask(shownSequence); draw(); };
const seats = async sequence => { shownSequence = sequence; free = []; clearChoice(); await reload(); };
const pickParty = count => { window.partyPresses = (window.partyPresses || 0) + 1; party = party === count ? 0 : count; draw(); };
const pickSeat = seat => {
	pressed = pressed.includes(seat) ? pressed.filter(value => value !== seat) : pressed.concat(seat).slice(-party);
	draw();
};
const raiseAlert = (text, confirmed) => {
	document.body.insertAdjacentHTML('beforeend', '<div role="dialog" aria-modal="true" class="cgv-modal modal-alert active"><p></p><button>확인</button></div>');
	const alert = document.body.lastElementChild;
	alert.firstElementChild.textContent = text;
	alert.lastElementChild.onclick = () => { alert.remove(); confirmed(); };
};
// CGV asks for the price, then for the hold. A refused price query raises an
// alert whose button clears the choice and reads the seats again. A refused
// hold with a message does that by itself, together with the alert, a render
// after the answer; one without a message changes nothing.
const confirmSeats = async () => {
	if (window.priceRefusal) {
		const text = window.priceRefusal;
		window.priceRefusal = '';
		raiseAlert(text, () => { clearChoice(); reload(); });
		return;
	}
	const answer = await (await fetch('/api/v1/content/seatTemp/seatTempPrmp', {method: 'POST'})).json();
	if (answer.statusCode === 0) { paid = true; draw(); return; }
	if (!answer.statusMessage) return;
	await new Promise(done => setTimeout(done, 150));
	reload();
	clearChoice();
	raiseAlert(answer.statusMessage, () => {});
};
const ask = async sequence => {
	const answer = await fetch('/api/v1/booking/searchIfSeatData?siteNo=0013&scnYmd=' + date + '&scnsNo=018&scnSseq=' + sequence);
	const body = await answer.json();
	return body.data.items[0].seats.filter(seat => seat.seatStusCd === '00').map(seat => seat.seatRowNm + seat.seatNo);
};
const change = sequence => {
	if (sequence !== window.startsSoon) { seats(sequence); return; }
	document.body.insertAdjacentHTML('beforeend', '<div role="dialog">선택하신 시간은 곧 영화가 시작되는 일정입니다.' +
		'<button>취소</button><button>확인</button></div>');
	const dialog = document.body.lastElementChild;
	dialog.lastElementChild['__reactProps$fixture'] = {onClick() { dialog.remove(); seats(sequence); }};
};
const openSeats = async sequence => { await queued(%d); history.pushState({}, '', '/cnm/selectVisitorCnt'); seats(sequence); };
addEventListener('popstate', () => { cinema(); pickDate(date); });
queued(%d).then(() => { cinema(); pickDate(date); });
</script></body>`

func newFakeCGV(t *testing.T) (*fakeCGV, *Adapter) {
	t.Helper()
	if testing.Short() {
		t.Skip("launches installed Chromium with local pages only")
	}
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Close)
	now := time.Now().In(domain.KoreaLocation)
	fake := &fakeCGV{answers: map[string]fakeSeatAnswer{}, loadCode: 200}
	for days := 3; days < 5; days++ {
		fake.dates = append(fake.dates, now.AddDate(0, 0, days).Format("20060102"))
	}
	if err := root.browserContext.Route("**/*", func(route playwright.Route) { go fake.answer(route) }); err != nil {
		t.Fatal(err)
	}
	return fake, root
}

func (fake *fakeCGV) answer(route playwright.Route) {
	parsed, err := url.Parse(route.Request().URL())
	if err != nil || parsed.Hostname() != "cgv.co.kr" {
		_ = route.Abort()
		return
	}
	query := parsed.Query()
	switch parsed.Path {
	case bookingCinemaPath:
		fake.mu.Lock()
		fake.loads++
		status, dates := fake.loadCode, fake.dates
		queue, queuePress := fake.queue, fake.queuePress
		fake.mu.Unlock()
		quoted := make([]string, len(dates))
		for index, date := range dates {
			quoted[index] = fmt.Sprintf("'%s'", date)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{Status: playwright.Int(status),
			ContentType: playwright.String("text/html; charset=utf-8"), Body: fmt.Sprintf(fakeCGVPage, strings.Join(quoted, ","), queuePress.Milliseconds(), queue.Milliseconds())})
	case scheduleResponsePath:
		rows := make([]string, 0, 3)
		for index, clocks := range [][2]string{{"1000", "1252"}, {"1310", "1602"}, {"1620", "1912"}} {
			rows = append(rows, fmt.Sprintf(`{"siteNo":"0013","siteNm":"용산아이파크몰","movNo":"30001323","movNm":"오디세이","scnsNo":"018","scnsNm":"IMAX관","scnYmd":%q,"scnSseq":"%d","scnsrtTm":%q,"scnendTm":%q,"frSeatCnt":"3","stcnt":"3"}`,
				query.Get("scnYmd"), index+1, clocks[0], clocks[1]))
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{ContentType: playwright.String("application/json"),
			Body: `{"statusCode":0,"data":[` + strings.Join(rows, ",") + `]}`})
	case seatDataPath:
		key := query.Get("scnYmd") + "/" + query.Get("scnSseq")
		fake.mu.Lock()
		fake.asked = append(fake.asked, key)
		answer := fake.answers[key]
		fake.mu.Unlock()
		time.Sleep(answer.delay)
		if answer.status == 0 {
			answer.status = 200
		}
		// Seat A19 is free in the fixture. B1 is freed on request.
		body := seatSnapshotFixture
		if answer.free == "B1" {
			body = strings.Replace(body, `"seatStusCd":"01","seatStusNm":"판매","seatSaleYn":"N"`, `"seatStusCd":"00","seatStusNm":"미정","seatSaleYn":"Y"`, 1)
		}
		if answer.taken {
			body = strings.Replace(body, `"seatStusCd":"00","seatStusNm":"미정"`, `"seatStusCd":"01","seatStusNm":"판매"`, 1)
		}
		_ = route.Fulfill(playwright.RouteFulfillOptions{Status: playwright.Int(answer.status), Headers: answer.headers,
			ContentType: playwright.String("application/json"), Body: body})
	case seatHoldPath:
		hold := fakeHoldAnswer{status: 200, body: `{"statusCode":0,"statusMessage":"조회 되었습니다."}`}
		fake.mu.Lock()
		if len(fake.holds) > 0 {
			hold, fake.holds = fake.holds[0], fake.holds[1:]
			fake.answers[hold.showing] = hold.seats
		}
		fake.mu.Unlock()
		_ = route.Fulfill(playwright.RouteFulfillOptions{Status: playwright.Int(hold.status),
			ContentType: playwright.String("application/json"), Body: hold.body})
	default:
		_ = route.Abort()
	}
}

func (fake *fakeCGV) set(date int, sequence string, answer fakeSeatAnswer) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.answers[fake.dates[date]+"/"+sequence] = answer
}

func (fake *fakeCGV) setDates(dates []string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.dates = dates
}

func (fake *fakeCGV) counts() (loads int, asked []string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.loads, slices.Clone(fake.asked)
}

func (fake *fakeCGV) showtime(t *testing.T, date int, sequence string) domain.Showtime {
	t.Helper()
	clocks := map[string][2]string{"1": {"1000", "1252"}, "2": {"1310", "1602"}, "3": {"1620", "1912"}}[sequence]
	day, err := canonicalProviderDate(fake.dates[date])
	if err != nil {
		t.Fatal(err)
	}
	entry, err := scheduleEntryFromProviderRow(providerScheduleRow{
		SiteNo: "0013", MovieNo: "30001323", MovieTitle: "오디세이", AuditoriumNo: "018", AuditoriumName: "IMAX관",
		Sequence: sequence, Date: day, StartClock: clocks[0], EndClock: clocks[1],
	}, domain.Theater{ID: "theater", Name: "용산아이파크몰"})
	if err != nil {
		t.Fatal(err)
	}
	showtime := entry.Showtime
	showtime.TheaterRegion, showtime.TheaterName = "서울", "용산아이파크몰"
	return showtime
}

func freeLabels(selection seatSelection) string {
	var free []string
	for _, seat := range selection.live {
		if seat.Available {
			free = append(free, seat.Label)
		}
	}
	slices.Sort(free)
	return strings.Join(free, ",")
}

func TestLooksShareOneSeatPageAcrossShowtimesAndDates(t *testing.T) {
	fake, root := newFakeCGV(t)
	fake.set(0, "2", fakeSeatAnswer{free: "B1"})
	fake.set(1, "3", fakeSeatAnswer{free: "B1"})
	var observed []string
	root.observeSeats = func(showtime domain.Showtime, seats []domain.LiveSeat, _ time.Time) {
		observed = append(observed, showtime.SourceKey+" "+liveSeatByLabel(seats, "B1").StatusCode)
	}
	looked := make([]string, 0, 5)
	for _, step := range []struct {
		date           int
		sequence, path string
		free           string
	}{
		{0, "1", seatPathNewLoad, "A19"},
		{0, "2", seatPathSamePage, "A19,B1"},
		{0, "2", seatPathSamePage, "A19,B1"}, // the refresh button
		{1, "3", seatPathSameSite, "A19,B1"},
		{1, "1", seatPathSamePage, "A19"},
	} {
		showtime := fake.showtime(t, step.date, step.sequence)
		started := time.Now()
		selection, err := root.openSeats(t.Context(), showtime, 3)
		if err != nil {
			t.Fatalf("%s: %v", showtime.SourceKey, err)
		}
		t.Logf("%s by %s in %s", showtime.SourceKey, root.seatPath, time.Since(started).Round(time.Millisecond))
		looked = append(looked, showtime.SourceKey+" "+liveSeatByLabel(selection.live, "B1").StatusCode)
		if root.seatPath != step.path || freeLabels(selection) != step.free {
			t.Fatalf("%s: path %s with %s free, want %s with %s", showtime.SourceKey, root.seatPath, freeLabels(selection), step.path, step.free)
		}
	}
	if !slices.Equal(observed, looked) {
		t.Fatalf("observed %v, want every look once: %v", observed, looked)
	}
	loads, asked := fake.counts()
	want := []string{fake.dates[0] + "/1", fake.dates[0] + "/2", fake.dates[0] + "/2", fake.dates[1] + "/3", fake.dates[1] + "/1"}
	if loads != 1 || !slices.Equal(asked, want) {
		t.Fatalf("site loads = %d, seat requests = %v; want 1 and %v", loads, asked, want)
	}
	if key, _ := root.SeatPageOpen(); !strings.HasSuffix(key, "/018") {
		t.Fatalf("open seat page = %q", key)
	}
	if err := root.CheckSeatPage(t.Context()); err != nil || !root.seatPage.checked {
		t.Fatalf("CheckSeatPage() = %v, checked = %t", err, root.seatPage.checked)
	}
}

func TestALateAnswerForAnotherShowtimeIsNotReadAsThisOnes(t *testing.T) {
	fake, root := newFakeCGV(t)
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); err != nil {
		t.Fatal(err)
	}
	// Showtime 2 answers only after showtime 3 was asked for, and has B1.
	fake.set(0, "2", fakeSeatAnswer{free: "B1", delay: 400 * time.Millisecond})
	fake.set(0, "3", fakeSeatAnswer{delay: 800 * time.Millisecond})
	if clicked, err := root.clickSeatPageShowtime(fake.showtime(t, 0, "2")); err != nil || !clicked {
		t.Fatalf("clickSeatPageShowtime() = %t, %v", clicked, err)
	}
	selection, err := root.openSeats(t.Context(), fake.showtime(t, 0, "3"), 3)
	if err != nil || freeLabels(selection) != "A19" {
		t.Fatalf("free = %s, error %v; want A19 of showtime 3, not showtime 2's seats", freeLabels(selection), err)
	}
}

func TestSeatsAreReadyToPressAfterAChangeOfShowtime(t *testing.T) {
	fake, root := newFakeCGV(t)
	for _, sequence := range []string{"1", "2"} {
		if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, sequence), 3); err != nil {
			t.Fatal(err)
		}
	}
	id := fake.showtime(t, 0, "2").ID
	for range 2 { // a second try on the page must not take the party size back
		if err := root.readySeatPage(id, []string{"A19"}); err != nil {
			t.Fatal(err)
		}
	}
	state, err := root.readSeatChoice()
	if err != nil || !slices.Equal(state.Enabled, []string{"A19"}) {
		t.Fatalf("offered seats = %v, %v; want A19", state.Enabled, err)
	}
	if presses, err := root.page.Evaluate("window.partyPresses"); err != nil || presses != 1 {
		t.Fatalf("party size presses = %v (%v), want 1", presses, err)
	}
	if err := root.readySeatPage(fake.showtime(t, 0, "1").ID, []string{"A19"}); !errors.Is(err, ErrUIContractChanged) {
		t.Fatalf("readySeatPage() for a showtime the page left = %v, want a refusal", err)
	}
}

func TestAPageThatLostTheShowtimeLoadsTheSiteAgain(t *testing.T) {
	fake, root := newFakeCGV(t)
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); err != nil {
		t.Fatal(err)
	}
	if err := root.evaluate(`(() => { window.unlisted = '3'; seats('1'); return true; })()`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "3"), 3); err != nil {
		t.Fatal(err)
	}
	if loads, _ := fake.counts(); loads != 2 || root.seatPath != seatPathNewLoad {
		t.Fatalf("site loads = %d by %s, want a second load", loads, root.seatPath)
	}
}

func TestAShowtimeThatStartsSoonIsConfirmedInPlace(t *testing.T) {
	fake, root := newFakeCGV(t)
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); err != nil {
		t.Fatal(err)
	}
	if err := root.evaluate(`(() => { window.startsSoon = '2'; return true; })()`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "2"), 3); err != nil {
		t.Fatal(err)
	}
	if loads, _ := fake.counts(); loads != 1 || root.seatPath != seatPathSamePage {
		t.Fatalf("site loads = %d by %s, want the open page", loads, root.seatPath)
	}
}

func TestARefusedBrowserStopsInsteadOfLoadingAgain(t *testing.T) {
	for name, test := range map[string]struct {
		answer fakeSeatAnswer
		want   error
	}{
		"blocked":        {fakeSeatAnswer{status: 403}, ErrProviderAccessBlocked},
		"security check": {fakeSeatAnswer{status: 403, headers: map[string]string{"cf-mitigated": "challenge"}}, ErrCaptchaRequired},
	} {
		t.Run(name, func(t *testing.T) {
			fake, root := newFakeCGV(t)
			if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); err != nil {
				t.Fatal(err)
			}
			fake.set(0, "2", test.answer)
			_, err := root.openSeats(t.Context(), fake.showtime(t, 0, "2"), 3)
			loads, asked := fake.counts()
			if !errors.Is(err, test.want) || loads != 1 || len(asked) != 2 {
				t.Fatalf("error = %v after %d loads and %d seat requests; want %v without another try", err, loads, len(asked), test.want)
			}
			if key, _ := root.SeatPageOpen(); key != "" {
				t.Fatalf("the refused page is still offered as %q", key)
			}
		})
	}
	t.Run("site", func(t *testing.T) {
		fake, root := newFakeCGV(t)
		fake.loadCode = 403
		if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); !errors.Is(err, ErrProviderAccessBlocked) {
			t.Fatalf("error = %v, want %v", err, ErrProviderAccessBlocked)
		}
	})
}

// A kept page lists the dates CGV offered when it was loaded.
func TestADateOpenedAfterThePageWasLoadedIsFoundByLoadingAgain(t *testing.T) {
	fake, root := newFakeCGV(t)
	opened := fake.dates[1]
	fake.setDates(fake.dates[:1])
	if _, err := root.openSeats(t.Context(), fake.showtime(t, 0, "1"), 3); err != nil {
		t.Fatal(err)
	}
	fake.setDates(append(slices.Clone(fake.dates), opened))
	noticed := 0
	ctx := WithSiteLoadNotice(t.Context(), func() { noticed++ })
	for look := range 2 { // the second look stays on the page
		if _, err := root.openSeats(ctx, fake.showtime(t, 1, "1"), 3); err != nil {
			t.Fatal(err)
		}
		if want := [...]string{seatPathNewLoad, seatPathSamePage}[look]; noticed != 1 || root.seatPath != want {
			t.Fatalf("look %d went by %s with %d loads noticed, want %s with 1", look+1, root.seatPath, noticed, want)
		}
	}
	if loads, _ := fake.counts(); loads != 2 {
		t.Fatalf("site loads = %d, want a second load", loads)
	}
}
