package cgv

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeatHoldAnswerDecidesWhetherTheSeatsAreKept(t *testing.T) {
	type answer struct {
		status int
		body   string
		header string
	}
	var mu sync.Mutex
	hold := answer{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case seatHoldPath:
			mu.Lock()
			current := hold
			mu.Unlock()
			if current.header != "" {
				writer.Header().Set("cf-mitigated", current.header)
			}
			writer.WriteHeader(current.status)
			_, _ = fmt.Fprint(writer, current.body)
		case seatHoldPath + "Cncl":
			// Releasing an earlier hold is a different request and may fail
			// without saying anything about the new one.
			writer.WriteHeader(http.StatusInternalServerError)
		default:
			writer.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(writer, `<script>window.released = false;
				fetch('%sCncl', {method: 'POST'}).finally(() => { window.released = true; });</script>
				<button onclick="fetch('%s', {method: 'POST'})">선택완료</button>`, seatHoldPath, seatHoldPath)
		}
	}))
	defer server.Close()
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for name, test := range map[string]struct {
		answer  answer
		refusal string
		blocked error
		known   bool
		code    string
		message string
	}{
		"CGV accepts the hold":      {answer{200, `{"statusCode":0,"statusMessage":"조회 되었습니다."}`, ""}, "", nil, true, "0", "조회 되었습니다."},
		"CGV refuses with an error": {answer{409, `{"statusCode":"4001","statusMessage":"이미 선택된 좌석입니다."}`, ""}, "HTTP 409", nil, true, "4001", "이미 선택된 좌석입니다."},
		"CGV refuses with its code": {answer{200, `{"statusCode":4001,"statusMessage":"이미 선택된 좌석입니다."}`, ""}, `code 4001 "이미 선택된 좌석입니다."`, nil, true, "4001", "이미 선택된 좌석입니다."},
		"the login has expired":     {answer{200, `{"statusCode":-1001,"statusMessage":"로그인이 필요합니다."}`, ""}, "", ErrAuthenticationRequired, true, "-1001", "로그인이 필요합니다."},
		"answer without CGV's code": {answer{200, `ok`, ""}, "", nil, false, "", ""},
		"CGV refuses the browser":   {answer{403, `blocked`, ""}, "", ErrProviderAccessBlocked, false, "", ""},
		"CGV asks for a check":      {answer{403, `<html>`, "challenge"}, "", ErrCaptchaRequired, false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			hold = test.answer
			mu.Unlock()
			root.resetSeatHoldResponses()
			if err := root.navigate(server.URL); err != nil {
				t.Fatal(err)
			}
			if _, err := root.page.WaitForFunction("window.released === true", nil); err != nil {
				t.Fatal(err)
			}
			if err := root.confirmSeatSelection(); err != nil {
				t.Fatal(err)
			}
			held, err := root.verifySeatHold(t.Context(), "showtime", []string{"D3", "D4"})
			if held != (err == nil && test.code == "0") {
				t.Fatalf("held = %t after %v and code %q", held, err, test.code)
			}
			if test.blocked != nil && (!errors.Is(err, test.blocked) || strings.Contains(err.Error(), "no longer selectable")) {
				t.Fatalf("verifySeatHold() error = %v, want %v and no try for other seats", err, test.blocked)
			}
			if test.refusal == "" && test.blocked == nil && err != nil {
				t.Fatalf("verifySeatHold() error = %v, want the hold accepted", err)
			}
			if test.refusal != "" && (err == nil || !strings.Contains(err.Error(), "seats D3,D4 are no longer selectable") ||
				!strings.Contains(err.Error(), test.refusal)) {
				t.Fatalf("verifySeatHold() error = %v, want a refusal naming %s", err, test.refusal)
			}
			root.seatHoldMu.Lock()
			captured := append([]seatHoldResponse(nil), root.seatHoldResponses...)
			root.seatHoldMu.Unlock()
			want := seatHoldResponse{httpStatus: test.answer.status, challenged: test.answer.header != "", known: test.known, code: test.code, message: test.message}
			if len(captured) != 1 || captured[0] != want {
				t.Fatalf("hold answers = %+v, want only %+v", captured, want)
			}
		})
	}
}

// CGV asks for the price before it holds seats. When that is refused it raises
// an alert and never sends the hold.
func TestSeatHoldEndsAtOnceWhenCGVRaisesAnAlertInstead(t *testing.T) {
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.page.SetContent(`<div role="dialog" id="busy">처리 중입니다.</div>
		<button onclick="setTimeout(() => {
			document.querySelector('#busy').remove();
			document.body.insertAdjacentHTML('beforeend',
				'<div role=dialog>이미 판매된 좌석입니다.<button onclick=this.parentNode.remove()>확인</button></div>');
		}, 150)">선택완료</button>`); err != nil {
		t.Fatal(err)
	}
	root.resetSeatHoldResponses()
	if err := root.confirmSeatSelection(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = root.verifySeatHold(t.Context(), "showtime", []string{"D3"})
	if err == nil || !strings.Contains(err.Error(), "no longer selectable") || !strings.Contains(err.Error(), "이미 판매된 좌석입니다.") {
		t.Fatalf("verifySeatHold() error = %v, want CGV's alert", err)
	}
	if elapsed := time.Since(started); elapsed >= seatHoldResponseTimeout {
		t.Fatalf("the alert was noticed after %s", elapsed)
	}
	if text := root.seatAlertText(); text != "" {
		t.Fatalf("the alert %q still covers the seats", text)
	}
}

// The page asks for the price first. When CGV refuses the browser there, the
// page sends no hold, and other seats would only meet the same refusal.
func TestARefusedPriceQueryIsNotReadAsLostSeats(t *testing.T) {
	const pricePath = "/api/v1/content/searchMovAtktSeatPrcList"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == pricePath {
			writer.Header().Set("cf-mitigated", "challenge")
			writer.WriteHeader(http.StatusForbidden)
			return
		}
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(writer, `<button onclick="fetch('%s', {method: 'POST'})">선택완료</button>`, pricePath)
	}))
	defer server.Close()
	root, err := NewAdapter(t.Context(), localBrowserTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.navigate(server.URL); err != nil {
		t.Fatal(err)
	}
	root.resetSeatHoldResponses()
	if err := root.confirmSeatSelection(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = root.verifySeatHold(t.Context(), "showtime", []string{"D3"})
	if !errors.Is(err, ErrCaptchaRequired) || strings.Contains(err.Error(), "no longer selectable") {
		t.Fatalf("verifySeatHold() error = %v, want the security check", err)
	}
	if elapsed := time.Since(started); elapsed >= seatHoldResponseTimeout {
		t.Fatalf("the refusal was noticed after %s", elapsed)
	}
	// Outside a confirmation the same refusal says nothing about seats.
	root.noteRefusalBeforeHold(seatHoldResponse{httpStatus: http.StatusForbidden})
	root.resetSeatHoldResponses()
	root.seatHoldSentAt = time.Now()
	root.noteRefusalBeforeHold(seatHoldResponse{httpStatus: http.StatusForbidden})
	if root.seatHoldRefusal != nil {
		t.Fatal("a refusal after the hold request hides its answer")
	}
}
