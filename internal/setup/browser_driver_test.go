// Part of PullCue Core. Copyright, and additional terms under section 7 of the licence: see COPYRIGHT.
// SPDX-License-Identifier: AGPL-3.0-only

package setup

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// This file drives the browser for the browser tests: the few commands of
// Chrome's DevTools protocol they need, as JSON messages that each end with a
// zero byte, over the standard input and output of the command that runs it.
// https://chromedevtools.github.io/devtools-protocol/ describes them.

// browserWait is how long the browser may take for any one thing.
const browserWait = 10 * time.Second

// browser is a running Chromium.
type browser struct {
	// dir is a directory the browser sees too, under the same path.
	dir string
	in  io.WriteCloser
	log *syncBuffer

	mu      sync.Mutex
	lastID  int
	answers map[int]chan cdpMessage
	// events is what the one open page is told about. A test opens one page,
	// and no two tests run at once.
	events func(method string, params json.RawMessage)
	// gone is closed when the browser has ended.
	gone chan struct{}
}

// cdpMessage is a message of the DevTools protocol, either way.
type cdpMessage struct {
	ID        int             `json:"id,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// startBrowser runs command, which runs Chromium, until the test ends.
// Chromium takes every host name for addr, so that it reaches nothing else.
func startBrowser(t *testing.T, command, addr string) *browser {
	t.Helper()
	b := &browser{dir: t.TempDir(), log: &syncBuffer{}, answers: map[int]chan cdpMessage{}, gone: make(chan struct{})}
	cmd := exec.Command(command, b.dir,
		"--host-resolver-rules=MAP * "+addr, "--ignore-certificate-errors",
		// Fewer of the calls Chromium makes for itself.
		"--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-features=AutofillServerCommunication")
	cmd.Stderr = b.log
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b.in = in
	go b.read(out)
	t.Cleanup(func() {
		_ = in.Close()
		<-b.gone
		_ = cmd.Wait()
	})
	return b
}

// read hands each message from the browser to whoever waits for it.
func (b *browser) read(out io.Reader) {
	defer close(b.gone)
	r := bufio.NewReader(out)
	for {
		data, err := r.ReadBytes(0)
		if err != nil {
			return
		}
		var m cdpMessage
		if err := json.Unmarshal(bytes.TrimSuffix(data, []byte{0}), &m); err != nil {
			continue
		}
		b.mu.Lock()
		answer, events := b.answers[m.ID], b.events
		delete(b.answers, m.ID)
		b.mu.Unlock()
		switch {
		case answer != nil:
			answer <- m
		case m.Method != "" && events != nil:
			events(m.Method, m.Params)
		}
	}
}

// call sends the browser a command, to a page's session if it is not empty,
// and reads the answer into result if it is not nil.
func (b *browser) call(session, method string, params map[string]any, result any) error {
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if params == nil {
		data = []byte("{}")
	}
	answer := make(chan cdpMessage, 1)
	b.mu.Lock()
	b.lastID++
	msg, err := json.Marshal(cdpMessage{ID: b.lastID, SessionID: session, Method: method, Params: data})
	if err == nil {
		b.answers[b.lastID] = answer
		_, err = b.in.Write(append(msg, 0))
	}
	b.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", method, err, b.log)
	}
	select {
	case m := <-answer:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(m.Result, result)
	case <-b.gone:
		return fmt.Errorf("%s: the browser has ended:\n%s", method, b.log)
	case <-time.After(browserWait):
		return fmt.Errorf("%s: no answer from the browser", method)
	}
}

// page is a page of the browser, in a profile of its own.
type page struct {
	t       *testing.T
	b       *browser
	profile string
	session string
	// shown gets a report each time the browser shows a page, and downloads
	// the state of each download that ended.
	shown     chan shownPage
	downloads chan string

	mu sync.Mutex
	// complaints are the errors the browser logged to its console, a breach
	// of the content security policy among them.
	complaints []string
	// notKept is why the browser loaded a page again on Back.
	notKept []string
}

// shownPage is what a page held at the moment the browser showed it, before
// the page's own script could change it again.
type shownPage struct {
	// Kept says that the browser had kept the page as it was left, and did
	// not load it.
	Kept bool
	// Text is the page's text, and Values what is in its boxes.
	Text   string
	Values []string
}

// reportShown reports every page as it is shown. It is added to a page before
// the page's own script, so it runs before it.
const reportShown = `addEventListener("pageshow", (event) => reportPage(JSON.stringify({
	Kept: event.persisted,
	Text: document.documentElement.textContent,
	Values: Array.from(document.querySelectorAll("input, textarea"), (box) => box.value),
})))`

// newPage opens an empty page. The test fails if anything on the pages it
// opens makes the browser complain.
func (b *browser) newPage(t *testing.T) *page {
	t.Helper()
	p := &page{t: t, b: b, shown: make(chan shownPage, 100), downloads: make(chan string, 10)}
	b.mu.Lock()
	b.events = p.event
	b.mu.Unlock()

	var profile struct{ BrowserContextID string }
	p.must(b.call("", "Target.createBrowserContext", nil, &profile))
	p.profile = profile.BrowserContextID
	var target struct{ TargetID string }
	p.must(b.call("", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": p.profile}, &target))
	var attached struct{ SessionID string }
	p.must(b.call("", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached))
	p.session = attached.SessionID
	p.must(b.call("", "Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "eventsEnabled": true,
		"downloadPath": b.dir, "browserContextId": p.profile}, nil))
	for _, method := range []string{"Page.enable", "Runtime.enable", "Log.enable"} {
		p.do(method, nil)
	}
	p.do("Runtime.addBinding", map[string]any{"name": "reportPage"})
	p.do("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": reportShown})

	t.Cleanup(func() {
		p.must(b.call("", "Target.disposeBrowserContext", map[string]any{"browserContextId": p.profile}, nil))
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, c := range p.complaints {
			t.Errorf("the browser complained: %s", c)
		}
	})
	return p
}

func (p *page) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// do sends the page a command whose answer does not matter.
func (p *page) do(method string, params map[string]any) {
	p.t.Helper()
	p.must(p.b.call(p.session, method, params, nil))
}

// event takes note of what the browser tells about the page.
func (p *page) event(method string, params json.RawMessage) {
	var e struct {
		Name    string
		Payload string
		State   string
		Entry   struct{ Level, Source, Text, URL string }
		// NotRestoredExplanations say why a page was not shown as it was
		// left.
		NotRestoredExplanations []struct{ Reason string }
		// ExceptionDetails is an error the page's script did not catch.
		ExceptionDetails struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	_ = json.Unmarshal(params, &e)
	complain := func(format string, args ...any) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.complaints = append(p.complaints, fmt.Sprintf(format, args...))
	}
	switch method {
	case "Runtime.bindingCalled":
		var s shownPage
		if e.Name == "reportPage" && json.Unmarshal([]byte(e.Payload), &s) == nil {
			p.shown <- s
		}
	case "Page.backForwardCacheNotUsed":
		p.mu.Lock()
		defer p.mu.Unlock()
		p.notKept = nil
		for _, r := range e.NotRestoredExplanations {
			p.notKept = append(p.notKept, r.Reason)
		}
	case "Browser.downloadProgress":
		if e.State == "completed" || e.State == "canceled" {
			p.downloads <- e.State
		}
	case "Log.entryAdded":
		// The browser also gives advice, and logs a page answered with an
		// error status, as a refused sign-in is. A missing asset counts.
		if e.Entry.Level != "error" && e.Entry.Level != "warning" ||
			e.Entry.Source == "network" && !strings.Contains(e.Entry.URL, AssetsPath) {
			return
		}
		complain("%s: %s: %s %s", e.Entry.Level, e.Entry.Source, e.Entry.Text, e.Entry.URL)
	case "Runtime.exceptionThrown":
		complain("%s %s", e.ExceptionDetails.Text, e.ExceptionDetails.Exception.Description)
	}
}

// try evaluates a JavaScript expression in the page, waiting for it if it is
// a promise, and reads its value into v if v is not nil. The browser does so
// also where the page itself may run no script.
func (p *page) try(js string, v any) error {
	var r struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct {
			Exception struct{ Description string }
		}
	}
	if err := p.b.call(p.session, "Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return fmt.Errorf("%s: %s", js, r.ExceptionDetails.Exception.Description)
	}
	if v == nil || r.Result.Value == nil {
		return nil
	}
	return json.Unmarshal(r.Result.Value, v)
}

func (p *page) eval(js string, v any) {
	p.t.Helper()
	p.must(p.try(js, v))
}

// until waits until a JavaScript condition holds. While one page gives way to
// the next there is none to ask, which counts as not yet.
func (p *page) until(js string) {
	p.t.Helper()
	var err error
	for deadline := time.Now().Add(browserWait); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var ok bool
		if err = p.try(js, &ok); err == nil && ok {
			return
		}
	}
	var text string
	_ = p.try(`location.href + "\n" + document.body.innerText`, &text)
	p.t.Fatalf("never true: %s (last error %v). The page is\n%s", js, err, text)
}

// sees waits until the page is loaded and shows text.
func (p *page) sees(text string) {
	p.t.Helper()
	p.until(`document.readyState === "complete" && document.body.innerText.includes(` + strconv.Quote(text) + `)`)
}

// open goes to a path of PullCue, as from the address bar.
func (p *page) open(path, text string) {
	p.t.Helper()
	p.do("Page.navigate", map[string]any{"url": testBase + path})
	p.sees(text)
}

// rest waits until the browser has nothing left to do for the page. A page
// left sooner is sometimes not kept: what the browser still had to say about
// it, such as which forms it has, arrives once it is put away and drops it.
func (p *page) rest() {
	p.t.Helper()
	p.eval("new Promise((done) => requestIdleCallback(() => done()))", nil)
}

// back goes back some pages, as the browser's Back button does, and gives what
// the browser showed. It fails the test if the browser did not show the page
// it had kept, since a page it loads again shows nothing about a kept one.
func (p *page) back(pages int) shownPage {
	p.t.Helper()
	for len(p.shown) > 0 {
		<-p.shown
	}
	var h struct {
		CurrentIndex int
		Entries      []struct{ ID int }
	}
	p.must(p.b.call(p.session, "Page.getNavigationHistory", nil, &h))
	if h.CurrentIndex < pages {
		p.t.Fatal("there is no page to go back to")
	}
	p.do("Page.navigateToHistoryEntry", map[string]any{"entryId": h.Entries[h.CurrentIndex-pages].ID})
	select {
	case s := <-p.shown:
		if !s.Kept {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.t.Fatalf("the browser loaded the page again and did not show the one it had kept, so this test proves nothing. Its reasons: %v", p.notKept)
		}
		return s
	case <-time.After(browserWait):
		p.t.Fatal("going back showed no page")
		return shownPage{}
	}
}

// element is a JavaScript expression for the one element a CSS selector
// names.
func element(selector string) string {
	return "document.querySelector(" + strconv.Quote(selector) + ")"
}

// visible reports whether a person can see an element.
func (p *page) visible(selector string) bool {
	p.t.Helper()
	var ok bool
	p.eval(element(selector)+".checkVisibility()", &ok)
	return ok
}

// click clicks an element with the mouse, so it has to be in sight with
// nothing over it.
func (p *page) click(selector string) {
	p.t.Helper()
	var at struct {
		X, Y float64
		Hit  bool
	}
	p.eval(`(() => {
		const el = `+element(selector)+`;
		if (!el) return {X: 0, Y: 0, Hit: false};
		el.scrollIntoView({block: "center", behavior: "instant"});
		const box = el.getClientRects()[0] || {left: 0, top: 0, width: 0, height: 0};
		const X = box.left + box.width / 2, Y = box.top + box.height / 2;
		return {X, Y, Hit: box.width > 0 && el.contains(document.elementFromPoint(X, Y))};
	})()`, &at)
	if !at.Hit {
		p.t.Fatalf("%s cannot be clicked", selector)
	}
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		p.do("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": at.X, "y": at.Y, "button": "left", "clickCount": 1})
	}
}

// fill puts text in a box as pasting it does, in place of what it held.
func (p *page) fill(selector, text string) {
	p.t.Helper()
	p.eval(element(selector)+".focus(); "+element(selector)+".select()", nil)
	p.do("Input.insertText", map[string]any{"text": text})
	if got := p.value(selector); got != text {
		p.t.Fatalf("%s holds %q after pasting %q", selector, got, text)
	}
}

// value is what a box holds.
func (p *page) value(selector string) string {
	p.t.Helper()
	var v string
	p.eval(element(selector)+".value", &v)
	return v
}

// choose picks a file, of the browser's directory, in a file box.
func (p *page) choose(selector, file string) {
	p.t.Helper()
	var box struct{ Result struct{ ObjectID string } }
	p.must(p.b.call(p.session, "Runtime.evaluate", map[string]any{"expression": element(selector)}, &box))
	p.do("DOM.setFileInputFiles", map[string]any{"objectId": box.Result.ObjectID, "files": []string{file}})
}

// download clicks a link that saves a file, and gives the file saved under
// name.
func (p *page) download(selector, name string) string {
	p.t.Helper()
	p.click(selector)
	select {
	case state := <-p.downloads:
		if state != "completed" {
			p.t.Fatalf("the download was %s", state)
		}
	case <-time.After(browserWait):
		p.t.Fatalf("%s saved nothing", selector)
	}
	file := p.b.dir + "/" + name
	data, err := os.ReadFile(file)
	if err != nil {
		files, _ := os.ReadDir(p.b.dir)
		p.t.Fatalf("%v: the browser saved %v", err, files)
	}
	p.must(os.Remove(file))
	return string(data)
}

// address is where a link leads.
func (p *page) address(selector string) string {
	p.t.Helper()
	var href string
	p.eval(element(selector)+".href", &href)
	return href
}

// opens reports whether the browser finds anything at an address, by going
// there.
func (p *page) opens(address string) bool {
	p.t.Helper()
	var r struct{ ErrorText string }
	p.must(p.b.call(p.session, "Page.navigate", map[string]any{"url": address}, &r))
	return r.ErrorText == ""
}

// clipboard is the text last copied. It lets the page read the clipboard,
// which the setup pages never do. Writing to it stays as it is for anyone.
func (p *page) clipboard() string {
	p.t.Helper()
	p.must(p.b.call("", "Browser.setPermission", map[string]any{"origin": testOrigin, "browserContextId": p.profile,
		"permission": map[string]any{"name": "clipboard-read"}, "setting": "granted"}, nil))
	var text string
	p.eval("navigator.clipboard.readText()", &text)
	return text
}

// tooWide says what makes the page wider than its window, or is empty if it
// is not. It looks with every disclosure open.
func (p *page) tooWide() string {
	p.t.Helper()
	var wide []string
	p.eval(`(() => {
		const closed = Array.from(document.querySelectorAll("details:not([open])"));
		closed.forEach((el) => { el.open = true; });
		const width = document.documentElement.clientWidth;
		const full = document.documentElement.scrollWidth;
		// The elements past the edge are a help to find the cause. There are
		// none when it is text that overflows its element.
		const wide = full <= width ? [] : ["the page is " + full + " px wide in a window of " + width + " px"].concat(
			Array.from(document.querySelectorAll("body *")).filter((el) => el.getBoundingClientRect().right > width)
				.map((el) => el.tagName.toLowerCase() + " " + el.textContent.trim().slice(0, 80)));
		closed.forEach((el) => { el.open = false; });
		return wide;
	})()`, &wide)
	return strings.Join(wide, "\n")
}
