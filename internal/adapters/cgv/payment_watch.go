package cgv

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mxschmitt/playwright-go"
)

const (
	bookingPagesPath = "/cnm/"
	// paymentReadTimeout bounds one reading of a payment page. Playwright's
	// evaluation has no limit of its own and waits for as long as a native
	// dialog stands on the page.
	paymentReadTimeout = 2 * time.Second
	// tabCloseTimeout bounds the closing of a tab. A dialog in another window
	// that shares the tab's renderer keeps the tab from closing for as long as
	// it stands, and it may be a question the paying person is reading.
	tabCloseTimeout = 3 * time.Second
)

var errTabCloseTimeout = errors.New("CGV booking tab did not close in time")

// paymentWatch is what Cineko notes about the browser once a person has taken
// over the payment. One watch covers the whole browser, because CGV and the
// card providers open windows of their own.
type paymentWatch struct {
	mu      sync.Mutex
	started bool
	// leftBooking is set once any page went where a payment can be made.
	leftBooking bool
	// dialogs holds the native dialogs that wait for the person. A dialog
	// that closed before it was noted is held as false until it is.
	dialogs map[playwright.Dialog]bool
	// closing holds the pages Cineko is closing, or nil for every page of the
	// browser. A dialog there would keep the page from closing for as long as
	// it stands, so it is answered at once.
	closing map[playwright.Page]struct{}
	reading map[playwright.Page]struct{}
}

// HandOverPayment leaves the browser to the person who pays: native dialogs
// of every page, payment pop-ups included, stay open for them. Without a
// listener Playwright answers "cancel" before anyone has read the question.
// From here on the watch also notes whether a page went where a payment can
// be made.
func (adapter *Adapter) HandOverPayment() {
	root := adapter.rootAdapter()
	if root == nil || root.browserContext == nil {
		return
	}
	watch := &root.payment
	if !watch.start() {
		return
	}
	root.browserContext.OnDialog(watch.dialogOpened)
	root.browserContext.OnDialogClosed(watch.dialogClosed)
	root.browserContext.OnFrameNavigated(func(frame playwright.Frame) {
		if page := frame.Page(); page != nil && page.MainFrame() == frame {
			watch.visited(frame.URL())
		}
	})
	// A window that opens has its address before its navigation is reported.
	root.browserContext.OnPage(func(page playwright.Page) { watch.visited(page.URL()) })
	for _, page := range root.browserContext.Pages() {
		watch.visited(page.URL())
	}
}

// PaymentEvidence reads from the open payment window what it proves. paid
// means CGV's page reported a finished movie purchase, lapsed that it says
// the seats were given back. leftBooking is false only while no page has
// left CGV's booking pages, and then nothing can have been paid.
func (adapter *Adapter) PaymentEvidence() (paid, lapsed, leftBooking bool) {
	root := adapter.rootAdapter()
	if root == nil || root.browserContext == nil {
		return false, false, true
	}
	for _, page := range root.browserContext.Pages() {
		state := root.payment.read(page)
		paid, lapsed = paid || state.paid, lapsed || state.lapsed
	}
	root.payment.mu.Lock()
	defer root.payment.mu.Unlock()
	return paid, lapsed, root.payment.leftBooking || !root.payment.started
}

func (watch *paymentWatch) start() bool {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if watch.started {
		return false
	}
	watch.started = true
	watch.dialogs = make(map[playwright.Dialog]bool)
	watch.closing = make(map[playwright.Page]struct{})
	watch.reading = make(map[playwright.Page]struct{})
	return true
}

func (watch *paymentWatch) dialogOpened(dialog playwright.Dialog) {
	watch.mu.Lock()
	closing := watch.isClosing(dialog.Page())
	if _, closed := watch.dialogs[dialog]; closed {
		delete(watch.dialogs, dialog)
	} else {
		watch.dialogs[dialog] = true
	}
	watch.mu.Unlock()
	if closing {
		_ = dialog.Dismiss()
	}
}

func (watch *paymentWatch) dialogClosed(dialog playwright.Dialog) {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if watch.dialogs[dialog] {
		delete(watch.dialogs, dialog)
		return
	}
	watch.dialogs[dialog] = false
}

// isClosing is called with watch.mu held.
func (watch *paymentWatch) isClosing(page playwright.Page) bool {
	_, one := watch.closing[page]
	_, every := watch.closing[nil]
	return one || every
}

// closePage answers the dialogs of a page that is about to close and those
// it still opens; a nil page stands for every page of the browser. Closing a
// page waits for its dialog without a limit, and so does every other call on
// the page.
func (watch *paymentWatch) closePage(page playwright.Page) {
	watch.mu.Lock()
	if !watch.started {
		watch.mu.Unlock()
		return
	}
	watch.closing[page] = struct{}{}
	open := make([]playwright.Dialog, 0, len(watch.dialogs))
	for dialog, waiting := range watch.dialogs {
		if waiting && watch.isClosing(dialog.Page()) {
			open = append(open, dialog)
		}
	}
	watch.mu.Unlock()
	for _, dialog := range open {
		_ = dialog.Dismiss()
	}
}

func (watch *paymentWatch) visited(address string) {
	if onBookingPages(address) {
		return
	}
	watch.mu.Lock()
	watch.leftBooking = true
	watch.mu.Unlock()
}

// onBookingPages reports whether address is a page nothing can be paid on:
// a blank page, CGV's home page, or the booking pages up to the seats. CGV's
// seat page itself sends the browser to /mpy/ to pay.
func onBookingPages(address string) bool {
	if address == "" || address == "about:blank" {
		return true
	}
	parsed, err := url.Parse(address)
	return err == nil && cgvPage(parsed) &&
		(parsed.Path == "" || parsed.Path == "/" || strings.HasPrefix(parsed.Path, bookingPagesPath))
}

func cgvPage(address *url.URL) bool {
	return address.Hostname() == "cgv.co.kr" || address.Hostname() == "www.cgv.co.kr"
}

type paymentPageState struct{ paid, lapsed bool }

// paymentPageScript recognizes only what CGV's own scripts contain. Their
// purchase report, with movie items marked "[mov]", is sent when a payment
// has gone through, and the sentence is the one the seat page shows when the
// time to pay is over.
const paymentPageScript = `(() => {
	const reports = Array.isArray(window.dataLayer) ? window.dataLayer : [];
	const movie = item => String((item && item.item_id) || '').startsWith('[mov]');
	const text = document.body ? document.body.innerText || '' : '';
	return [
		reports.some(report => report && report.event === 'ga_ecommerce' && report.ep_event_action === 'purchase' &&
			report.ecommerce && Array.isArray(report.ecommerce.items) && report.ecommerce.items.some(movie)),
		location.pathname === '/cnm/selectVisitorCnt' && text.includes('이용 시간이 초과되어 선택 좌석은 초기화됩니다.'),
	];
})()`

// extendHoldScript accepts CGV's own offer to hold the seats for five more
// minutes. The seat page makes it once for each hold, two minutes before the
// time to pay is over (read from its scripts on 2026-12-29). The notice that
// comes instead of a second offer has the same title and no such question.
const extendHoldScript = `(() => {
	if (location.pathname !== '/cnm/selectVisitorCnt') return false;
	const text = element => (element.innerText || '').replace(/\s+/g, ' ').trim();
	const visible = element => {
		const rect = element.getBoundingClientRect();
		return rect.width > 0 && rect.height > 0 && getComputedStyle(element).visibility !== 'hidden';
	};
	const buttons = root => Array.from(root.querySelectorAll('button')).filter(visible);
	for (const button of buttons(document)) {
		if (button.disabled || text(button) !== '확인') continue;
		// The question must stand in a box around the button that holds no
		// buttons but the dialog's own.
		for (let box = button.parentElement; box && buttons(box).length <= 3; box = box.parentElement) {
			if (!text(box).includes('5분 더 연장하시겠습니까?')) continue;
			button.click();
			return true;
		}
	}
	return false;
})()`

// ExtendHold accepts CGV's offer to hold the seats longer, if the payment
// window shows it. It reports that it accepted, which is not yet proof that
// CGV went along: PaymentEvidence still tells when the seats are gone.
func (adapter *Adapter) ExtendHold() bool {
	root := adapter.rootAdapter()
	if root == nil || root.browserContext == nil {
		return false
	}
	for _, page := range root.browserContext.Pages() {
		if root.payment.ask(page, extendHoldScript) == true {
			return true
		}
	}
	return false
}

// read inspects one of CGV's pages.
func (watch *paymentWatch) read(page playwright.Page) paymentPageState {
	answers, _ := watch.ask(page, paymentPageScript).([]any)
	if len(answers) != 2 {
		return paymentPageState{}
	}
	return paymentPageState{paid: answers[0] == true, lapsed: answers[1] == true}
}

// ask runs script on one of CGV's pages. A page that a dialog blocks, that
// does not answer in time, or that belongs to a card provider answers nil.
func (watch *paymentWatch) ask(page playwright.Page, script string) any {
	address, err := url.Parse(page.URL())
	if err != nil || !cgvPage(address) || !watch.beginRead(page) {
		return nil
	}
	result := make(chan any, 1)
	go func() {
		defer watch.endRead(page)
		value, err := page.Evaluate(script)
		if err != nil {
			value = nil
		}
		result <- value
	}()
	timer := time.NewTimer(paymentReadTimeout)
	defer timer.Stop()
	select {
	case value := <-result:
		return value
	case <-timer.C:
		return nil
	}
}

// beginRead allows one reading of a page at a time. A reading that a dialog
// caught ends with the dialog, so readings must not pile up behind it.
func (watch *paymentWatch) beginRead(page playwright.Page) bool {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if _, reading := watch.reading[page]; reading || !watch.started {
		return false
	}
	for dialog, waiting := range watch.dialogs {
		if waiting && dialog.Page() == page {
			return false
		}
	}
	watch.reading[page] = struct{}{}
	return true
}

func (watch *paymentWatch) endRead(page playwright.Page) {
	watch.mu.Lock()
	delete(watch.reading, page)
	watch.mu.Unlock()
}
