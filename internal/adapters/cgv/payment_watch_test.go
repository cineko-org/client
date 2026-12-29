package cgv

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"testing"
	"time"

	"github.com/mxschmitt/playwright-go"
)

// The web UI and the browser factory find these methods by their signature,
// so a changed one would silently switch them off.
var _ interface {
	HandOverPayment()
	PaymentEvidence() (paid, lapsed, leftBooking bool)
	ExtendHold() bool
} = (*Adapter)(nil)

// paymentBrowser opens a payment tab whose every request is answered from
// the test. The proxy serves this machine only, so that no request can reach
// CGV even if it were not answered.
func paymentBrowser(t *testing.T) (root, tab *Adapter) {
	t.Helper()
	config := localBrowserTestConfig(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Hostname() != "127.0.0.1" {
			http.Error(writer, "outside of the test", http.StatusForbidden)
			return
		}
		(&httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}}).ServeHTTP(writer, request)
	}))
	t.Cleanup(proxy.Close)
	config.Proxy = &BrowserProxy{Server: proxy.URL}
	root, err := NewAdapter(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(root.Close)
	if err := root.browserContext.Route("**/*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			ContentType: playwright.String("text/html; charset=utf-8"), Body: "<body><p>결제하기</p></body>",
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := root.page.Goto(homeURL); err != nil {
		t.Fatal(err)
	}
	tab, err = root.OpenTab(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tab.Close)
	if _, err := tab.page.Goto("https://cgv.co.kr/cnm/selectVisitorCnt"); err != nil {
		t.Fatal(err)
	}
	return root, tab
}

func within(t *testing.T, what string, done func() bool) {
	t.Helper()
	const limit = 5 * time.Second
	deadline := time.Now().Add(limit)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, limit)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitingDialogs(root *Adapter) int {
	root.payment.mu.Lock()
	defer root.payment.mu.Unlock()
	count := 0
	for _, waiting := range root.payment.dialogs {
		if waiting {
			count++
		}
	}
	return count
}

func TestNativeDialogsStayOpenOnlyAfterTheHandOver(t *testing.T) {
	root, tab := paymentBrowser(t)
	if answer, err := tab.page.Evaluate(`confirm('before')`); err != nil || answer != false {
		t.Fatalf("dialog before the hand-over = %v, %v; want it canceled at once", answer, err)
	}
	root.HandOverPayment()
	root.HandOverPayment()
	// The person answers in Chrome itself, not through Playwright's dialog.
	session, err := root.browserContext.NewCDPSession(tab.page)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.Send("Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	answered := make(chan any, 1)
	go func() {
		answer, _ := tab.page.Evaluate(`confirm('pay?')`)
		answered <- answer
	}()
	within(t, "the payment dialog", func() bool { return waitingDialogs(root) == 1 })
	started := time.Now()
	if paid, lapsed, left := tab.PaymentEvidence(); paid || lapsed || left || time.Since(started) > time.Second {
		t.Fatalf("evidence behind a dialog = %t/%t/%t after %v, want nothing at once", paid, lapsed, left, time.Since(started))
	}
	select {
	case answer := <-answered:
		t.Fatalf("the dialog was answered with %v before the person did", answer)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := session.Send("Page.handleJavaScriptDialog", map[string]any{"accept": true}); err != nil {
		t.Fatal(err)
	}
	if answer := <-answered; answer != true {
		t.Fatalf("the person's answer = %v, want true", answer)
	}
	within(t, "forgetting the answered dialog", func() bool { return waitingDialogs(root) == 0 })
}

func TestAnOpenDialogDoesNotKeepThePaymentPageOpen(t *testing.T) {
	root, tab := paymentBrowser(t)
	root.HandOverPayment()
	// The page asks again as soon as it is answered.
	_, _ = tab.page.Evaluate(`setTimeout(() => { for (let i = 0; i < 3; i++) confirm('pay?'); }, 0)`)
	within(t, "the payment dialog", func() bool { return waitingDialogs(root) == 1 })
	closed := make(chan error, 1)
	go func() { closed <- tab.CloseWithError() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing the payment page waits for its dialog")
	}
}

// openPaymentPopUp has the payment page open a window.
func openPaymentPopUp(t *testing.T, root, tab *Adapter) playwright.Page {
	t.Helper()
	// The window holds a page of its own, because Playwright's request routing
	// is not safe against a window that is just opening.
	if _, err := tab.page.Evaluate(`{ window.open(URL.createObjectURL(new Blob(['card'], {type: 'text/html'}))); }`); err != nil {
		t.Fatal(err)
	}
	within(t, "the pop-up", func() bool { return len(root.browserContext.Pages()) == 3 })
	popup := root.browserContext.Pages()[2]
	_ = popup.WaitForLoadState()
	return popup
}

// A pop-up can share the renderer of the page that opened it, and its dialog
// then keeps that page from closing.
func TestAQuestionInAPopUpDoesNotHoldUpClosing(t *testing.T) {
	for name, test := range map[string]struct {
		visits []string
		script string
	}{
		"own window":            {script: `setTimeout(() => confirm('card?'), 0)`},
		"card provider":         {visits: []string{"https://card.example.test/pay"}, script: `setTimeout(() => confirm('card?'), 0)`},
		"back on CGV's results": {visits: []string{"https://card.example.test/pay", "https://cgv.co.kr/mpy/result"}, script: `setTimeout(() => { alert('canceled'); window.close() }, 0)`},
	} {
		t.Run(name, func(t *testing.T) {
			root, tab := paymentBrowser(t)
			root.HandOverPayment()
			if _, err := tab.page.Goto("https://cgv.co.kr/mpy/main"); err != nil {
				t.Fatal(err)
			}
			popup := openPaymentPopUp(t, root, tab)
			for _, address := range test.visits {
				_, _ = popup.Evaluate("setTimeout(() => { location.href = '" + address + "' }, 0)")
				within(t, address, func() bool { return popup.URL() == address })
				_ = popup.WaitForLoadState()
			}
			_, _ = popup.Evaluate(test.script)
			within(t, "the pop-up's dialog", func() bool { return waitingDialogs(root) == 1 })
			for what, closing := range []struct {
				limit time.Duration
				close func() error
			}{{tabCloseTimeout + time.Second, tab.CloseWithError}, {5 * time.Second, root.CloseWithError}} {
				closed := make(chan error, 1)
				go func() { closed <- closing.close() }()
				select {
				case err := <-closed:
					if err != nil && !errors.Is(err, errTabCloseTimeout) {
						t.Fatal(err)
					}
				case <-time.After(closing.limit):
					t.Fatalf("closing %s takes longer than %v", []string{"the tab", "the browser"}[what], closing.limit)
				}
			}
		})
	}
}

func TestDialogsOfPaymentPopUpsStayOpen(t *testing.T) {
	root, tab := paymentBrowser(t)
	root.HandOverPayment()
	popup := openPaymentPopUp(t, root, tab)
	_, _ = popup.Evaluate(`setTimeout(() => confirm('card?'), 0)`)
	within(t, "the pop-up's dialog", func() bool { return waitingDialogs(root) == 1 })
	if paid, lapsed, left := tab.PaymentEvidence(); paid || lapsed || !left {
		t.Fatalf("evidence with a card window open = %t/%t/%t, want only that a payment may have started", paid, lapsed, left)
	}
	if err := root.CloseWithError(); err != nil {
		t.Fatal(err)
	}
}

func TestPaymentEvidenceReadsOnlyWhatCGVShows(t *testing.T) {
	root, tab := paymentBrowser(t)
	if _, _, left := tab.PaymentEvidence(); !left {
		t.Fatal("a browser nobody watched counts as one where nothing was paid")
	}
	root.HandOverPayment()
	check := func(step string, wantPaid, wantLapsed, wantLeft bool) {
		t.Helper()
		if paid, lapsed, left := tab.PaymentEvidence(); paid != wantPaid || lapsed != wantLapsed || left != wantLeft {
			t.Fatalf("%s: paid/lapsed/left = %t/%t/%t, want %t/%t/%t", step, paid, lapsed, left, wantPaid, wantLapsed, wantLeft)
		}
	}
	check("seat page", false, false, false)
	run := func(script string) {
		t.Helper()
		if _, err := tab.page.Evaluate(script); err != nil {
			t.Fatal(err)
		}
	}
	run(`document.body.innerHTML = '<div>이용 시간이 초과되어 선택 좌석은 초기화됩니다.<br>좌석을 다시 선택해 주세요.</div>'`)
	check("seats given back", false, true, false)
	if _, err := tab.page.Goto("https://cgv.co.kr/mpy/main"); err != nil {
		t.Fatal(err)
	}
	within(t, "noting the payment page", func() bool { _, _, left := tab.PaymentEvidence(); return left })
	run(`window.dataLayer = [{event: 'ga_ecommerce', ep_event_action: 'begin_checkout', ecommerce: {items: [{item_id: '[mov]1'}]}},
		{event: 'ga_ecommerce', ep_event_action: 'purchase', ecommerce: {items: [{item_id: '[fo]1'}]}}, {event: undefined}]`)
	check("checkout and a snack purchase", false, false, true)
	run(`window.dataLayer.push({event: 'ga_ecommerce', ep_event_action: 'purchase', ecommerce: {items: [{item_id: '[mov]1'}]}})`)
	check("movie purchase", true, false, true)
	if _, err := tab.page.Goto("https://cgv.co.kr/cnm/selectVisitorCnt"); err != nil {
		t.Fatal(err)
	}
	check("back on the seat page", false, false, true)
}

func TestExtendHoldAcceptsOnlyCGVsOffer(t *testing.T) {
	root, tab := paymentBrowser(t)
	show := func(message, buttons string) {
		t.Helper()
		if _, err := tab.page.Evaluate(`([message, buttons]) => {
			window.pressed = [];
			document.body.innerHTML = '<main>' + '<button>1</button>'.repeat(4) + '<button>42,000원 결제하기</button><button>확인</button></main>' +
				(message && '<div><strong>결제 가능 시간 안내</strong><p>' + message + '</p><div>' + buttons + '</div></div>');
			document.querySelectorAll('button').forEach(button => button.addEventListener('click', () => {
				window.pressed.push((button.closest('main') ? 'page:' : 'dialog:') + button.innerText);
			}));
		}`, []any{message, buttons}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want bool, wantPressed string) {
		t.Helper()
		if got := root.ExtendHold(); got != want {
			t.Fatalf("%s: ExtendHold() = %t, want %t", step, got, want)
		}
		if pressed, err := tab.page.Evaluate(`window.pressed.join()`); err != nil || pressed != wantPressed {
			t.Fatalf("%s: pressed %q, %v; want %q", step, pressed, err, wantPressed)
		}
	}
	const offer = "결제 가능 시간이 2분 남았습니다.<br>5분 더 연장하시겠습니까?"
	const choice = "<button>취소</button><button>확인</button>"
	show(offer, choice)
	check("before the hand-over", false, "")
	root.HandOverPayment()
	check("the offer", true, "dialog:확인")
	show("", "")
	check("no dialog", false, "")
	show("결제 가능 시간이 2분 남았습니다. 시간 경과 후에는 좌석 선택화면으로 되돌아가니 서둘러주세요.", "<button>확인</button>")
	check("the last notice", false, "")
	show(offer, `<button>취소</button><button style="display:none">확인</button>`)
	check("an offer without a visible answer", false, "")
	if _, err := tab.page.Goto("https://cgv.co.kr/mpy/main"); err != nil {
		t.Fatal(err)
	}
	show(offer, choice)
	check("another page", false, "")
}

func TestOnBookingPages(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]bool{
		"": true, "about:blank": true, "https://cgv.co.kr": true, "https://cgv.co.kr/": true,
		"https://cgv.co.kr/cnm/selectVisitorCnt": true, "https://www.cgv.co.kr/cnm/movieBook/cinema?a=1": true,
		"https://cgv.co.kr/mpy/main": false, "https://cgv.co.kr/api/pg": false, "https://cgv.co.kr/mem/login": false,
		"https://card.example.test/cnm/": false, "chrome-error://chromewebdata/": false, "://bad": false,
	} {
		if got := onBookingPages(address); got != want {
			t.Errorf("onBookingPages(%q) = %t, want %t", address, got, want)
		}
	}
}
