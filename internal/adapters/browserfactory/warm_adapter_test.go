package browserfactory

import "testing"

type handedOverBrowser struct{ calls int }

func (browser *handedOverBrowser) HandOverPayment() { browser.calls++ }

func TestHandOverPaymentReachesABrowserThatCanBeHandedOver(t *testing.T) {
	browser := &handedOverBrowser{}
	handOverPayment(browser)
	handOverPayment(struct{}{})
	if browser.calls != 1 {
		t.Fatalf("hand-overs = %d, want 1", browser.calls)
	}
}
