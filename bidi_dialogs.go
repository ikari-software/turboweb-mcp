package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WebDriver BiDi dialog channel (turboweb-dak). Firefox has no
// chrome.debugger, so without BiDi the extension can only see dialogs through
// a page shim that has to answer them itself. With a BiDi session this server
// created, the session asks for unhandledPromptBehavior "ignore": the browser
// leaves every prompt open (beforeunload included, Firefox 129+) and reports
// it with browsingContext.userPromptOpened. Nothing is intercepted: a human's
// confirm opens on screen and is theirs to answer, while the agent learns of
// it and its calls to that tab fail at once naming the dialog. handle_dialogs
// answers one with browsingContext.handleUserPrompt.
//
// The tables here share dialogMu with the extension-pushed state in
// dialog_state.go.

type bidiDialogEntry struct {
	Type         string  `json:"type"`
	Message      string  `json:"message"`
	DefaultValue string  `json:"defaultValue,omitempty"`
	URL          string  `json:"url,omitempty"`
	Ts           int64   `json:"ts"`
	Handled      string  `json:"handled"`
	Response     *string `json:"response,omitempty"`
	Via          string  `json:"via"`
}

type bidiPrompt struct {
	d     openDialog
	entry *bidiDialogEntry
	timer *time.Timer // auto-dismiss; armed once the agent is told about the prompt
}

const (
	bidiDialogLogMax = 200
	// A beforeunload prompt opening this soon after an agent navigation or
	// reload of the tab ended is still that navigation's.
	bidiNavGrace = 3 * time.Second
)

var (
	bidiPrompts       = map[string]*bidiPrompt{}        // context → open prompt
	bidiDialogLogs    = map[string][]*bidiDialogEntry{} // context → log
	bidiPromptWake    = make(chan struct{})             // closed and replaced whenever a prompt opens
	bidiAutoDismissMs = int64(180000)
	bidiNavCount      = map[int]int{}       // tab → agent navigations in flight
	bidiNavUntil      = map[int]time.Time{} // tab → end of the grace after the last one
)

// bidiSessionCapabilities is what session.new asks for. The map form names
// beforeUnload explicitly: in the string form it is accepted automatically.
func bidiSessionCapabilities(stringForm bool) map[string]any {
	var behavior any = map[string]any{"default": "ignore", "beforeUnload": "ignore"}
	if stringForm {
		behavior = "ignore"
	}
	return map[string]any{"alwaysMatch": map[string]any{"unhandledPromptBehavior": behavior}}
}

// bidiDialogsActive reports whether the prompt channel is live: a BiDi
// session this server created with prompts left open.
func bidiDialogsActive() bool {
	c := getBiDi()
	return c != nil && c.promptsOwned
}

// installBiDiDialogHandlers wires the prompt events of client. Handlers run
// in order on the read loop and only hand off to a worker, so an opened
// event is never processed after its own closed event.
func installBiDiDialogHandlers(client *BiDiClient) []string {
	queue := make(chan func(), 256)
	go func() {
		for {
			select {
			case f := <-queue:
				f()
			case <-client.closed:
				return
			}
		}
	}()
	enqueue := func(f func()) {
		select {
		case queue <- f:
		case <-client.closed:
		}
	}
	client.OnEventOrdered("browsingContext.userPromptOpened", func(_ string, p json.RawMessage) {
		enqueue(func() { onBiDiPromptOpened(p) })
	})
	client.OnEventOrdered("browsingContext.userPromptClosed", func(_ string, p json.RawMessage) {
		enqueue(func() { onBiDiPromptClosed(p) })
	})
	client.OnEventOrdered("browsingContext.contextDestroyed", func(_ string, p json.RawMessage) {
		enqueue(func() { onBiDiContextDestroyed(p) })
	})
	return []string{"browsingContext.userPromptOpened", "browsingContext.userPromptClosed"}
}

func onBiDiPromptOpened(raw json.RawMessage) {
	var ev struct {
		Context      string `json:"context"`
		Type         string `json:"type"`
		Message      string `json:"message"`
		DefaultValue string `json:"defaultValue"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Context == "" {
		return
	}
	contextMapMu.RLock()
	url := contextURLs[ev.Context]
	contextMapMu.RUnlock()
	now := time.Now().UnixMilli()
	entry := &bidiDialogEntry{
		Type: ev.Type, Message: ev.Message, DefaultValue: ev.DefaultValue, URL: url,
		Ts: now, Handled: "pending", Via: "bidi",
	}

	// beforeunload raised by the agent's own navigate/reload: leave the page
	// as asked, so it never blocks the navigation.
	if ev.Type == "beforeunload" && bidiNavInFlight(ev.Context) {
		entry.Handled = "accepted (agent navigation)"
		dialogMu.Lock()
		appendBiDiLogLocked(ev.Context, entry)
		dialogMu.Unlock()
		go sendHandleUserPrompt(ev.Context, true, nil)
		return
	}

	dialogMu.Lock()
	if old := bidiPrompts[ev.Context]; old != nil && old.timer != nil {
		old.timer.Stop()
	}
	appendBiDiLogLocked(ev.Context, entry)
	bidiPrompts[ev.Context] = &bidiPrompt{
		d: openDialog{
			Type: ev.Type, Message: ev.Message, DefaultValue: ev.DefaultValue, URL: url, OpenedAt: now,
		},
		entry: entry,
	}
	close(bidiPromptWake)
	bidiPromptWake = make(chan struct{})
	dialogMu.Unlock()
}

func onBiDiPromptClosed(raw json.RawMessage) {
	var ev struct {
		Context  string `json:"context"`
		Accepted bool   `json:"accepted"`
		UserText string `json:"userText"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	dialogMu.Lock()
	defer dialogMu.Unlock()
	p := bidiPrompts[ev.Context]
	if p == nil {
		return // answered by us: already recorded
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	delete(bidiPrompts, ev.Context)
	if ev.Accepted {
		p.entry.Handled = "accepted in the browser"
		if p.d.Type == "prompt" {
			text := ev.UserText
			p.entry.Response = &text
		}
	} else {
		p.entry.Handled = "dismissed in the browser"
	}
}

func onBiDiContextDestroyed(raw json.RawMessage) {
	var ev struct {
		Context string `json:"context"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	dialogMu.Lock()
	defer dialogMu.Unlock()
	if p := bidiPrompts[ev.Context]; p != nil && p.timer != nil {
		p.timer.Stop()
	}
	delete(bidiPrompts, ev.Context)
	delete(bidiDialogLogs, ev.Context)
}

// forgetBiDiDialogs drops all prompt state when the BiDi connection goes.
func forgetBiDiDialogs() {
	dialogMu.Lock()
	defer dialogMu.Unlock()
	for _, p := range bidiPrompts {
		if p.timer != nil {
			p.timer.Stop()
		}
	}
	bidiPrompts = map[string]*bidiPrompt{}
	bidiDialogLogs = map[string][]*bidiDialogEntry{}
	bidiNavCount = map[int]int{}
	bidiNavUntil = map[int]time.Time{}
}

func appendBiDiLogLocked(ctxID string, e *bidiDialogEntry) {
	log := append(bidiDialogLogs[ctxID], e)
	if len(log) > bidiDialogLogMax {
		log = log[len(log)-bidiDialogLogMax:]
	}
	bidiDialogLogs[ctxID] = log
}

// --- tab ↔ context ---------------------------------------------------------

// chromiumRefPrefixes name browsers that never sit behind the BiDi session
// this channel serves (Firefox/Zen). A ref to one of their tabs must not be
// blocked by a Firefox tab that happens to share its number.
var chromiumRefPrefixes = []string{"chrome", "chromium", "arc", "brave", "edge", "msedge", "opera", "vivaldi"}

func isChromiumTabRef(s string) bool {
	name, _, ok := strings.Cut(strings.ToLower(s), "-")
	if !ok || !strings.Contains(s, ":") {
		return false
	}
	for _, p := range chromiumRefPrefixes {
		if name == p {
			return true
		}
	}
	return false
}

func bidiContextForTab(raw any) (string, bool) {
	if s, ok := raw.(string); ok && isChromiumTabRef(s) {
		return "", false
	}
	id := tabNum(raw)
	if id == 0 {
		return "", false
	}
	contextMapMu.RLock()
	defer contextMapMu.RUnlock()
	c, ok := tabToContext[id]
	return c, ok
}

// bidiHasUnmappedPrompt: an open prompt sits on a context no extension tab
// is known to own yet, so a tab lookup should refresh the mapping first.
func bidiHasUnmappedPrompt() bool {
	dialogMu.Lock()
	ctxs := make([]string, 0, len(bidiPrompts))
	for c := range bidiPrompts {
		ctxs = append(ctxs, c)
	}
	dialogMu.Unlock()
	contextMapMu.RLock()
	defer contextMapMu.RUnlock()
	for _, c := range ctxs {
		if tab, ok := contextToTab[c]; !ok || tab > 100000 {
			return true
		}
	}
	return false
}

// bidiResolveTab maps a tabId argument to its BiDi context, refreshing the
// mapping from the extension when an open prompt could be on an unmapped tab.
func bidiResolveTab(raw any) (string, bool) {
	ctx, ok := bidiContextForTab(raw)
	if !ok && bidiHasUnmappedPrompt() {
		_ = syncTabContextFromExtension()
		ctx, ok = bidiContextForTab(raw)
	}
	return ctx, ok
}

func bidiPromptCount() int {
	dialogMu.Lock()
	defer dialogMu.Unlock()
	return len(bidiPrompts)
}

// bidiPromptForTab returns the context and open prompt of the tab, if any.
func bidiPromptForTab(raw any) (string, *bidiPrompt) {
	if bidiPromptCount() == 0 {
		return "", nil
	}
	ctx, ok := bidiResolveTab(raw)
	if !ok {
		return "", nil
	}
	dialogMu.Lock()
	defer dialogMu.Unlock()
	return ctx, bidiPrompts[ctx]
}

func tabRefText(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	return strconv.Itoa(tabNum(raw))
}

// --- fail fast -------------------------------------------------------------

// bidiDialogBlocked is the BiDi twin of dialogBlocked: the refusal for a
// call to a tab frozen by an open prompt, or nil. Telling the agent about
// the prompt starts its auto-dismiss countdown.
func bidiDialogBlocked(action string, params map[string]any) error {
	if dialogExemptActions[action] || !bidiDialogsActive() {
		return nil
	}
	raw, ok := params["tabId"]
	if !ok || raw == nil {
		return nil
	}
	ctx, p := bidiPromptForTab(raw)
	if p == nil {
		return nil
	}
	return bidiBlockedError(tabRefText(raw), ctx, p)
}

func bidiBlockedError(tabRef, ctx string, p *bidiPrompt) error {
	dialogMu.Lock()
	armBiDiAutoDismissLocked(ctx, p)
	d := p.d
	dialogMu.Unlock()
	return fmt.Errorf("%s", dialogBlockedText(tabRef, d, time.Now()))
}

// The countdown starts when the agent first meets the prompt, not when it
// opened: a dialog the human left open on a tab the agent never touched is
// not the agent's to close.
func armBiDiAutoDismissLocked(ctxID string, p *bidiPrompt) {
	if p.timer != nil || bidiPrompts[ctxID] != p {
		return
	}
	ms := bidiAutoDismissMs
	p.d.AutoDismissAt = time.Now().UnixMilli() + ms
	p.timer = time.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
		dialogMu.Lock()
		still := bidiPrompts[ctxID] == p
		dialogMu.Unlock()
		if still {
			_, _ = bidiAnswerPrompt(ctxID, p, false, nil, fmt.Sprintf("auto-dismissed after %ds unanswered", ms/1000))
		}
	})
}

func getBiDiAutoDismissMs() int64 {
	dialogMu.Lock()
	defer dialogMu.Unlock()
	return bidiAutoDismissMs
}

func setBiDiAutoDismissMs(ms int64) {
	dialogMu.Lock()
	bidiAutoDismissMs = ms
	dialogMu.Unlock()
}

// withBiDiPromptWatch runs call, failing it at once if a prompt opens on its
// tab while it runs: the page is frozen, so it would only time out. Agent
// navigations are tracked so their own beforeunload is let through.
func withBiDiPromptWatch(action string, params map[string]any, call func() (json.RawMessage, error)) (json.RawMessage, error) {
	if !bidiDialogsActive() || dialogExemptActions[action] || params == nil || params["tabId"] == nil {
		return call()
	}
	if action == "navigate" || action == "navigate_history" || action == "page_reload" {
		if tab := tabNum(params["tabId"]); tab != 0 {
			bidiNavBegin(tab)
			defer bidiNavEnd(tab)
		}
	}
	type result struct {
		raw json.RawMessage
		err error
	}
	dialogMu.Lock()
	wake := bidiPromptWake
	dialogMu.Unlock()
	done := make(chan result, 1)
	go func() {
		raw, err := call()
		done <- result{raw, err}
	}()
	for {
		select {
		case r := <-done:
			return r.raw, r.err
		case <-wake:
			dialogMu.Lock()
			wake = bidiPromptWake
			dialogMu.Unlock()
			if err := bidiDialogBlocked(action, params); err != nil {
				return nil, err
			}
		}
	}
}

func bidiNavBegin(tab int) {
	dialogMu.Lock()
	bidiNavCount[tab]++
	dialogMu.Unlock()
}

func bidiNavEnd(tab int) {
	dialogMu.Lock()
	if bidiNavCount[tab]--; bidiNavCount[tab] <= 0 {
		delete(bidiNavCount, tab)
	}
	bidiNavUntil[tab] = time.Now().Add(bidiNavGrace)
	dialogMu.Unlock()
}

// bidiNavInFlight: an agent navigation of the context's tab is running or
// ended within bidiNavGrace.
func bidiNavInFlight(ctxID string) bool {
	dialogMu.Lock()
	tracking := len(bidiNavCount) > 0 || len(bidiNavUntil) > 0
	dialogMu.Unlock()
	if !tracking {
		return false
	}
	lookup := func() (int, bool) {
		contextMapMu.RLock()
		defer contextMapMu.RUnlock()
		tab, ok := contextToTab[ctxID]
		return tab, ok
	}
	navigating := func(tab int) bool {
		dialogMu.Lock()
		defer dialogMu.Unlock()
		return bidiNavCount[tab] > 0 || time.Now().Before(bidiNavUntil[tab])
	}
	tab, ok := lookup()
	if ok && navigating(tab) {
		return true
	}
	if ok && tab <= 100000 {
		return false // mapped to its extension tab, which is not navigating
	}
	// Unmapped, or only a synthetic ID while the navigation came through the
	// extension's tab ID. Runs on the dialog worker, not the read loop, so a
	// refresh is safe.
	_ = syncTabContextFromExtension()
	tab, ok = lookup()
	return ok && navigating(tab)
}

// --- answering -------------------------------------------------------------

func sendHandleUserPrompt(ctxID string, accept bool, userText *string) error {
	c, err := requireBiDi()
	if err != nil {
		return err
	}
	params := map[string]any{"context": ctxID, "accept": accept}
	if userText != nil {
		params["userText"] = *userText
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = c.Send(ctx, "browsingContext.handleUserPrompt", params)
	return err
}

// bidiAnswerPrompt closes prompt p on ctxID with browsingContext.handleUserPrompt.
// how overrides the recorded outcome (e.g. auto-dismissed).
func bidiAnswerPrompt(ctxID string, p *bidiPrompt, accept bool, promptText *string, how string) (*bidiDialogEntry, error) {
	dialogMu.Lock()
	if bidiPrompts[ctxID] != p {
		dialogMu.Unlock()
		return nil, errors.New("the dialog is no longer open")
	}
	delete(bidiPrompts, ctxID)
	if p.timer != nil {
		p.timer.Stop()
	}
	dialogMu.Unlock()

	var userText *string
	if accept && p.d.Type == "prompt" {
		text := p.d.DefaultValue
		if promptText != nil {
			text = *promptText
		}
		userText = &text
	}
	err := sendHandleUserPrompt(ctxID, accept, userText)

	dialogMu.Lock()
	defer dialogMu.Unlock()
	if err != nil {
		p.entry.Handled = "failed: " + err.Error()
		// Still open (not "no such alert"): keep refusing calls to the tab.
		if !strings.Contains(err.Error(), "no such alert") && bidiPrompts[ctxID] == nil {
			bidiPrompts[ctxID] = p
		}
		return p.entry, err
	}
	switch {
	case how != "":
		p.entry.Handled = how
	case accept:
		p.entry.Handled = "accepted"
	default:
		p.entry.Handled = "dismissed"
	}
	p.entry.Response = userText
	return p.entry, nil
}

// bidiDialogsReport is the BiDi part of a handle_dialogs call.
type bidiDialogsReport struct {
	Answered map[string]any
	Pending  *openDialog
	Dialogs  []bidiDialogEntry
}

// bidiHandleDialogs answers the tab's open prompt when the call says how
// (respond, or a mode other than off) and returns what BiDi knows about the
// tab. nil when the BiDi channel is not involved.
func bidiHandleDialogs(args map[string]any) (*bidiDialogsReport, error) {
	if !bidiDialogsActive() || args["tabId"] == nil {
		return nil, nil
	}
	raw := args["tabId"]
	ctx, p := bidiPromptForTab(raw)
	if ctx == "" {
		if c, ok := bidiContextForTab(raw); ok {
			ctx = c
		} else {
			return nil, nil
		}
	}
	rep := &bidiDialogsReport{}
	if p != nil {
		var accept *bool
		if r := toString(args["respond"]); r != "" {
			a := r == "accept"
			accept = &a
		} else if m := toString(args["mode"]); m != "" && m != "off" {
			a := m == "accept" || (m == "record" && (p.d.Type == "alert" || p.d.Type == "beforeunload"))
			accept = &a
		}
		if accept != nil {
			var promptText *string
			if s, ok := args["promptText"].(string); ok {
				promptText = &s
			}
			entry, err := bidiAnswerPrompt(ctx, p, *accept, promptText, "")
			if err != nil {
				return nil, fmt.Errorf("handle_dialogs: could not answer the %s over BiDi: %w", p.d.Type, err)
			}
			rep.Answered = map[string]any{"type": entry.Type, "message": entry.Message, "handled": entry.Handled}
			if entry.Response != nil {
				rep.Answered["response"] = *entry.Response
			}
		} else {
			dialogMu.Lock()
			armBiDiAutoDismissLocked(ctx, p)
			d := p.d
			dialogMu.Unlock()
			rep.Pending = &d
		}
	}
	dialogMu.Lock()
	for _, e := range bidiDialogLogs[ctx] {
		rep.Dialogs = append(rep.Dialogs, *e)
	}
	if toBool(args["clear"]) {
		delete(bidiDialogLogs, ctx)
	}
	dialogMu.Unlock()
	if rep.Answered == nil && rep.Pending == nil && len(rep.Dialogs) == 0 {
		return nil, nil
	}
	return rep, nil
}

// mergeBiDiDialogs folds rep into the extension's handle_dialogs result.
func mergeBiDiDialogs(out map[string]any, rep *bidiDialogsReport) map[string]any {
	if out == nil {
		out = map[string]any{}
	}
	if rep.Answered != nil {
		out["answered"] = rep.Answered
		delete(out, "note") // the extension's "no dialog is waiting" is about its own view
	}
	if rep.Pending != nil {
		out["pending"] = rep.Pending
	}
	dialogs, _ := out["dialogs"].([]any)
	for _, e := range rep.Dialogs {
		dialogs = append(dialogs, e)
	}
	if dialogs == nil {
		dialogs = []any{}
	}
	out["dialogs"] = dialogs
	out["bidi"] = true
	return out
}
