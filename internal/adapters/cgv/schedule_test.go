package cgv

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cineko-org/client/internal/domain"
)

func TestParseDateStripButtonAcceptsOrderSpacingAndMonth(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  dateStripButton
		date  bool
	}{
		{name: "compact", label: "오늘12", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "spaced", label: "오늘 12", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "wide spacing", label: "오늘     12", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "reversed spaced", label: "12 오늘", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "reversed compact", label: "12오늘", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "punctuation", label: "오늘 · 12", want: dateStripButton{marker: "오늘", day: 12}, date: true},
		{name: "tomorrow", label: "내일 20", want: dateStripButton{marker: "내일", day: 20}, date: true},
		{name: "weekday", label: "수12", want: dateStripButton{marker: "수", day: 12}, date: true},
		{name: "leading zero", label: "토 02", want: dateStripButton{marker: "토", day: 2}, date: true},
		{name: "first of month", label: "금 1.1", want: dateStripButton{marker: "금", month: 1, day: 1}, date: true},
		{name: "reversed first of month", label: "12.1 화", want: dateStripButton{marker: "화", month: 12, day: 1}, date: true},
		{name: "unrelated text", label: "오늘 상영 12"},
		{name: "party size", label: "3"},
		{name: "showtime", label: "25:30- 28:10 54/624석"},
		{name: "time filter", label: "18시 이후"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, date := parseDateStripButton(test.label)
			if date != test.date || got != test.want {
				t.Fatalf("parseDateStripButton(%q) = %+v, %t; want %+v, %t", test.label, got, date, test.want, test.date)
			}
		})
	}
}

func TestDateStripButtonFollowsTheServiceDayPastMidnight(t *testing.T) {
	at := func(value string) time.Time {
		parsed, err := time.ParseInLocation("2006-01-02 15:04", value, domain.KoreaLocation)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	date := func(value string) time.Time { return at(value + " 00:00") }
	today := dateStripButton{marker: "오늘", day: 19}
	tomorrow := dateStripButton{marker: "내일", day: 20}
	tests := []struct {
		name   string
		button dateStripButton
		target time.Time
		now    time.Time
		want   bool
	}{
		// Before midnight the strip and the clock agree.
		{name: "today in the evening", button: today, target: date("2026-12-19"), now: at("2026-12-19 21:00"), want: true},
		{name: "tomorrow in the evening", button: tomorrow, target: date("2026-12-20"), now: at("2026-12-19 21:00"), want: true},
		// After midnight CGV still calls the 19th today and the 20th tomorrow.
		{name: "service day after midnight", button: today, target: date("2026-12-19"), now: at("2026-12-20 01:00"), want: true},
		{name: "calendar day shown as tomorrow", button: tomorrow, target: date("2026-12-20"), now: at("2026-12-20 01:00"), want: true},
		{name: "same number a month away", button: today, target: date("2027-01-19"), now: at("2026-12-20 01:00")},
		{name: "wrong day", button: today, target: date("2026-12-20"), now: at("2026-12-20 01:00")},
		{name: "weekday", button: dateStripButton{marker: "월", day: 21}, target: date("2026-12-21"), now: at("2026-12-20 01:00"), want: true},
		{name: "wrong weekday", button: dateStripButton{marker: "화", day: 21}, target: date("2026-12-21"), now: at("2026-12-20 01:00")},
		{name: "first of month", button: dateStripButton{marker: "금", month: 1, day: 1}, target: date("2027-01-01"), now: at("2026-12-20 01:00"), want: true},
		{name: "first of another month", button: dateStripButton{marker: "금", month: 2, day: 1}, target: date("2027-01-01"), now: at("2026-12-20 01:00")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.button.shows(test.target, test.now); got != test.want {
				t.Fatalf("%+v shows %s at %s = %t, want %t", test.button, test.target.Format(time.DateOnly), test.now.Format("2006-01-02 15:04"), got, test.want)
			}
		})
	}
}

func TestSelectDateUsesTheStripCGVShowsAfterMidnight(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := time.Now().In(domain.KoreaLocation)
	serviceDay := now.AddDate(0, 0, -1)
	weekdays := []string{"일", "월", "화", "수", "목", "금", "토"}
	later := now.AddDate(0, 0, 2)
	closed := now.AddDate(0, 0, 3)
	// The strip as CGV renders it after midnight, appearing late like the SPA does.
	page := `<script>
	window.chosen = '';
	setTimeout(() => {
	 for (const [label, disabled] of [
	  ['오늘 ` + serviceDay.Format("02") + `', false], ['내일 ` + now.Format("02") + `', false],
	  ['` + weekdays[later.Weekday()] + ` ` + later.Format("02") + `', false],
	  ['` + weekdays[closed.Weekday()] + ` ` + closed.Format("02") + `', true]]) {
	  const button = document.createElement('button');
	  button.textContent = label; button.disabled = disabled;
	  button.onclick = () => { window.chosen = label; };
	  document.body.append(button);
	 }
	}, 300);
	</script>`
	if err := root.page.SetContent(page); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct {
		date time.Time
		want string
	}{
		{serviceDay, "오늘 " + serviceDay.Format("02")},
		{now, "내일 " + now.Format("02")},
		{later, weekdays[later.Weekday()] + " " + later.Format("02")},
	} {
		if err := root.selectDate(target.date.Format(time.DateOnly)); err != nil {
			t.Fatalf("selectDate(%s) error = %v", target.date.Format(time.DateOnly), err)
		}
		if chosen, err := root.page.Evaluate("window.chosen"); err != nil || chosen != target.want {
			t.Fatalf("selectDate(%s) chose %v, %v; want %q", target.date.Format(time.DateOnly), chosen, err, target.want)
		}
	}
	for _, target := range []time.Time{closed, now.AddDate(0, 0, 9)} {
		err := root.selectDate(target.Format(time.DateOnly))
		if !errors.Is(err, ErrShowtimeClosed) {
			t.Fatalf("selectDate(%s) error = %v, want a closed-showtime error", target.Format(time.DateOnly), err)
		}
	}
}

func TestSelectDateReportsAPageWithoutADateStrip(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.page.SetContent(`<button>로그인</button>`); err != nil {
		t.Fatal(err)
	}
	err = root.selectDate(time.Now().In(domain.KoreaLocation).Format(time.DateOnly))
	if !errors.Is(err, ErrUIContractChanged) {
		t.Fatalf("selectDate() error = %v, want a UI-contract error", err)
	}
}

func TestCloseTheaterPickerClosesOnlyTheTheaterList(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const theaterList = `<div role="dialog" id="picker"><button onclick="window.pressed='picker'">닫기</button>
		<button>지역별</button><button>특별관</button><button>추천</button><button>서울(28)</button></div>`
	const notice = `<div role="dialog"><p>4면 SCREENX 안내</p><button onclick="window.pressed='notice'">닫기</button></div>`
	for _, test := range []struct {
		name, page, want string
	}{
		{"theater list still open", notice + theaterList, "picker"},
		{"another dialog is left alone", notice, ""},
		{"no dialog", `<button onclick="window.pressed='page'">닫기</button>`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := root.page.SetContent(`<script>window.pressed = '';</script>` + test.page); err != nil {
				t.Fatal(err)
			}
			if err := root.closeTheaterPicker(); err != nil {
				t.Fatalf("closeTheaterPicker() error = %v", err)
			}
			if pressed, err := root.page.Evaluate("window.pressed"); err != nil || pressed != test.want {
				t.Fatalf("pressed = %v (error %v), want %q", pressed, err, test.want)
			}
		})
	}
}

func TestSeatNodeDiagnosisNamesSeatsThatHaveNoSize(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.page.SetContent(`<div style="display:none" class="sheet"><button>A1</button><button>A2</button></div>
		<button>선택</button>`); err != nil {
		t.Fatal(err)
	}
	if raw, err := root.extractSeatNodes(); err != nil || len(raw) != 0 {
		t.Fatalf("extractSeatNodes() = %v, %v; want no sized seats", raw, err)
	}
	diagnosis := root.seatNodeDiagnosis()
	for _, want := range []string{`"seat_text":2`, `"seat_text_sized":0`, "div.sheet", "none"} {
		if !strings.Contains(diagnosis, want) {
			t.Fatalf("diagnosis %s does not mention %s", diagnosis, want)
		}
	}
}

// The strip can come up without the date, or with it disabled, and offer it a
// moment later.
func TestSelectDateWaitsForADateThatIsNotOfferedYet(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := time.Now().In(domain.KoreaLocation)
	target := now.AddDate(0, 0, 5)
	label := dateStripWeekdays[target.Weekday()] + " " + target.Format("02")
	for name, first := range map[string]string{
		"missing":  "",
		"disabled": `<button id="target" disabled>` + label + `</button>`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := root.page.SetContent(`<script>window.chosen = '';
				setTimeout(() => {
					document.querySelector('#target')?.remove();
					document.body.insertAdjacentHTML('beforeend', '<button onclick="window.chosen = this.textContent">` + label + `</button>');
				}, 900);</script>
				<button>오늘 ` + now.Format("02") + `</button>` + first); err != nil {
				t.Fatal(err)
			}
			if err := root.selectDate(target.Format(time.DateOnly)); err != nil {
				t.Fatalf("selectDate() error = %v, want the date chosen once it is offered", err)
			}
			if chosen, err := root.page.Evaluate("window.chosen"); err != nil || chosen != label {
				t.Fatalf("chose %v, %v; want %q", chosen, err, label)
			}
		})
	}
}
