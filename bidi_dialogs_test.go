package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mark3labs/mcp-go/mcp"
)

// fakeBiDi is a WebDriver BiDi endpoint: it answers every command (or the
// error reply picks) and pushes events on demand.
type fakeBiDi struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	conn  *websocket.Conn
	cmds  []map[string]any
	reply func(method string, params map[string]any) (errName string)
}

func newFakeBiDi(t *testing.T) *fakeBiDi {
	f := &fakeBiDi{t: t}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conn = c
		f.mu.Unlock()
		for {
			_, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			var cmd map[string]any
			_ = json.Unmarshal(data, &cmd)
			f.mu.Lock()
			f.cmds = append(f.cmds, cmd)
			reply := f.reply
			f.mu.Unlock()
			method, _ := cmd["method"].(string)
			params, _ := cmd["params"].(map[string]any)
			result := map[string]any{}
			if method == "browsingContext.getTree" {
				result["contexts"] = []any{map[string]any{"context": "ctx-42", "url": "https://shop.test/"}}
			}
			resp := map[string]any{"id": cmd["id"], "type": "success", "result": result}
			if reply != nil {
				if e := reply(method, params); e != "" {
					resp = map[string]any{"id": cmd["id"], "type": "error", "error": e, "message": e}
				}
			}
			f.write(resp)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBiDi) url() string { return "ws" + strings.TrimPrefix(f.srv.URL, "http") }

func (f *fakeBiDi) write(v any) {
	data, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conn != nil {
		_ = f.conn.WriteMessage(websocket.TextMessage, data)
	}
}

func (f *fakeBiDi) event(method string, params map[string]any) {
	f.write(map[string]any{"type": "event", "method": method, "params": params})
}

func (f *fakeBiDi) commands(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, c := range f.cmds {
		if c["method"] == method {
			p, _ := c["params"].(map[string]any)
			out = append(out, p)
		}
	}
	return out
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// withBiDiDialogs connects a client that owns its session to a fake
// browser whose tab 42 is context ctx-42.
func withBiDiDialogs(t *testing.T) *fakeBiDi {
	t.Helper()
	f := newFakeBiDi(t)
	client, err := ConnectBiDi(f.url())
	if err != nil {
		t.Fatal(err)
	}
	client.promptsOwned = true
	activateBiDi(client)
	registerTabContext(42, "ctx-42")
	t.Cleanup(func() {
		client.Close()
		waitUntil(t, "BiDi teardown", func() bool { return getBiDi() == nil })
		contextMapMu.Lock()
		delete(tabToContext, 42)
		delete(contextToTab, "ctx-42")
		contextMapMu.Unlock()
		forgetBiDiDialogs()
		setBiDiAutoDismissMs(180000)
	})
	waitUntil(t, "subscribe", func() bool { return len(f.commands("session.subscribe")) == 1 })
	return f
}

func openPrompt(t *testing.T, f *fakeBiDi, typ, message, def string) {
	t.Helper()
	before := bidiPromptCount()
	f.event("browsingContext.userPromptOpened", map[string]any{
		"context": "ctx-42", "type": typ, "message": message, "defaultValue": def, "handler": "ignore",
	})
	waitUntil(t, "prompt recorded", func() bool { return bidiPromptCount() > before })
}

func TestBiDiSessionLeavesPromptsOpen(t *testing.T) {
	f := newFakeBiDi(t)
	f.reply = func(method string, _ map[string]any) string {
		if method == "browsingContext.getTree" {
			return "invalid session id"
		}
		return ""
	}
	client, err := ConnectBiDi(f.url())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	owned, err := ensureBiDiSession(context.Background(), client)
	if err != nil || !owned {
		t.Fatalf("owned=%v err=%v", owned, err)
	}
	news := f.commands("session.new")
	caps, _ := json.Marshal(news[0]["capabilities"])
	if want := `{"alwaysMatch":{"unhandledPromptBehavior":{"beforeUnload":"ignore","default":"ignore"}}}`; string(caps) != want {
		t.Errorf("capabilities = %s, want %s", caps, want)
	}
	if !strings.Contains(strings.Join(installBiDiDialogHandlers(client), ","), "browsingContext.userPromptOpened") {
		t.Error("prompt events not subscribed")
	}
}

func TestBiDiSessionFallsBackToStringForm(t *testing.T) {
	f := newFakeBiDi(t)
	f.reply = func(method string, params map[string]any) string {
		switch method {
		case "browsingContext.getTree":
			return "invalid session id"
		case "session.new":
			caps, _ := json.Marshal(params["capabilities"])
			if strings.Contains(string(caps), "beforeUnload") {
				return "invalid argument"
			}
		}
		return ""
	}
	client, err := ConnectBiDi(f.url())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if owned, err := ensureBiDiSession(context.Background(), client); err != nil || !owned {
		t.Fatalf("owned=%v err=%v", owned, err)
	}
	news := f.commands("session.new")
	caps, _ := json.Marshal(news[len(news)-1]["capabilities"])
	if string(caps) != `{"alwaysMatch":{"unhandledPromptBehavior":"ignore"}}` {
		t.Errorf("fallback capabilities = %s", caps)
	}
}

func TestBiDiReusedSessionDoesNotOwnPrompts(t *testing.T) {
	f := newFakeBiDi(t)
	client, err := ConnectBiDi(f.url())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if owned, err := ensureBiDiSession(context.Background(), client); err != nil || owned {
		t.Fatalf("a reused session must not claim the prompt channel: owned=%v err=%v", owned, err)
	}
	if len(f.commands("session.new")) != 0 {
		t.Error("session.new sent although a session was live")
	}
}

func TestBiDiPromptFailsCallsFastUntilClosed(t *testing.T) {
	f := withBiDiDialogs(t)
	openPrompt(t, f, "confirm", "Leave this page?", "")

	_, err := send("get_html", map[string]any{"tabId": "zen-ab12:42"})
	if err == nil {
		t.Fatal("a call to the blocked tab should fail")
	}
	for _, want := range []string{
		`tab zen-ab12:42 is blocked by a native dialog: confirm("Leave this page?")`,
		"respond with handle_dialogs",
		"dismissed automatically in 180s",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q\nmissing %q", err, want)
		}
	}
	if _, err := resolveContext(42.0); err == nil || !strings.Contains(err.Error(), "blocked by a native dialog") {
		t.Errorf("BiDi tools should be refused the same way: %v", err)
	}
	for _, exempt := range []string{"handle_dialogs", "list_tabs", "close_tabs"} {
		if err := bidiDialogBlocked(exempt, map[string]any{"tabId": 42.0}); err != nil {
			t.Errorf("%s must stay usable: %v", exempt, err)
		}
	}
	if err := bidiDialogBlocked("get_html", map[string]any{"tabId": "chrome-ab12:42"}); err != nil {
		t.Errorf("a Chrome tab with the same number is not blocked: %v", err)
	}
	if err := bidiDialogBlocked("get_html", map[string]any{"tabId": 43.0}); err != nil {
		t.Errorf("another tab is not blocked: %v", err)
	}

	// The human answers it in the browser.
	f.event("browsingContext.userPromptClosed", map[string]any{"context": "ctx-42", "accepted": true, "type": "confirm"})
	waitUntil(t, "prompt closed", func() bool { return bidiPromptCount() == 0 })
	if err := bidiDialogBlocked("get_html", map[string]any{"tabId": 42.0}); err != nil {
		t.Errorf("still blocked after the dialog closed: %v", err)
	}
	dialogMu.Lock()
	handled := bidiDialogLogs["ctx-42"][0].Handled
	dialogMu.Unlock()
	if handled != "accepted in the browser" {
		t.Errorf("handled = %q", handled)
	}
	if len(f.commands("browsingContext.handleUserPrompt")) != 0 {
		t.Error("the human's dialog must not be answered by the server")
	}
}

func TestBiDiPromptFailsCallInFlight(t *testing.T) {
	f := withBiDiDialogs(t)
	release := make(chan struct{})
	defer close(release)
	errCh := make(chan error, 1)
	go func() {
		_, err := withBiDiPromptWatch("click", map[string]any{"tabId": 42.0}, func() (json.RawMessage, error) {
			<-release // the page is frozen: the call never answers
			return nil, errors.New("late")
		})
		errCh <- err
	}()
	time.Sleep(20 * time.Millisecond)
	f.event("browsingContext.userPromptOpened", map[string]any{"context": "ctx-42", "type": "alert", "message": "Saved"})
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), `alert("Saved")`) {
			t.Errorf("in-flight call error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the call in flight was not failed when the dialog opened")
	}
}

func dialogsReq(args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Name: "handle_dialogs", Arguments: args}}
}

func TestHandleDialogsAnswersOverBiDi(t *testing.T) {
	f := withBiDiDialogs(t)
	openPrompt(t, f, "prompt", "Quantity?", "1")

	var forwarded map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		forwarded, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{
			"mode": "unarmed", "via": "page", "pending": nil, "dialogs": []any{},
			"note": "No dialog is waiting",
		}}
	}, func() {
		res, err := handleHandleDialogs(context.Background(), dialogsReq(map[string]any{
			"tabId": 42.0, "respond": "accept", "promptText": "5",
		}))
		if err != nil || res.IsError {
			t.Fatalf("unexpected error: %v %s", err, extractText(t, res))
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(extractText(t, res)), &out)
		ans, _ := out["answered"].(map[string]any)
		if ans["handled"] != "accepted" || ans["response"] != "5" || out["note"] != nil || out["bidi"] != true {
			t.Errorf("result = %v", out)
		}
		dialogs, _ := out["dialogs"].([]any)
		if len(dialogs) != 1 || dialogs[0].(map[string]any)["via"] != "bidi" {
			t.Errorf("dialogs = %v", dialogs)
		}
	})
	calls := f.commands("browsingContext.handleUserPrompt")
	if len(calls) != 1 || calls[0]["context"] != "ctx-42" || calls[0]["accept"] != true || calls[0]["userText"] != "5" {
		t.Errorf("handleUserPrompt = %v", calls)
	}
	if _, ok := forwarded["respond"]; ok {
		t.Errorf("respond forwarded to the extension after BiDi answered: %v", forwarded)
	}
	if bidiPromptCount() != 0 {
		t.Error("answered prompt still pending")
	}
}

func TestHandleDialogsModeAnswersOverBiDi(t *testing.T) {
	f := withBiDiDialogs(t)
	openPrompt(t, f, "confirm", "Delete?", "")
	res, _ := handleHandleDialogs(context.Background(), dialogsReq(map[string]any{"tabId": 42.0, "mode": "record"}))
	if res.IsError {
		t.Fatalf("unexpected error: %s", extractText(t, res))
	}
	calls := f.commands("browsingContext.handleUserPrompt")
	if len(calls) != 1 || calls[0]["accept"] != false || calls[0]["userText"] != nil {
		t.Errorf("record must cancel a confirm: %v", calls)
	}
}

func TestHandleDialogsReadsPendingWithoutTouchingFrozenPage(t *testing.T) {
	f := withBiDiDialogs(t)
	openPrompt(t, f, "beforeunload", "", "")
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		t.Errorf("the frozen page must not be asked: %v", msg["action"])
		return map[string]any{"result": map[string]any{}}
	}, func() {
		res, _ := handleHandleDialogs(context.Background(), dialogsReq(map[string]any{"tabId": 42.0}))
		var out map[string]any
		_ = json.Unmarshal([]byte(extractText(t, res)), &out)
		pending, _ := out["pending"].(map[string]any)
		if pending["type"] != "beforeunload" || out["via"] != "bidi" || pending["autoDismissAt"] == 0.0 {
			t.Errorf("result = %v", out)
		}
	})
	if len(f.commands("browsingContext.handleUserPrompt")) != 0 {
		t.Error("reading must not answer")
	}
}

func TestBiDiPromptAutoDismissStartsWhenAgentMeetsIt(t *testing.T) {
	f := withBiDiDialogs(t)
	setBiDiAutoDismissMs(60)
	openPrompt(t, f, "confirm", "Human's own?", "")
	time.Sleep(150 * time.Millisecond)
	if len(f.commands("browsingContext.handleUserPrompt")) != 0 {
		t.Fatal("a dialog the agent never met was auto-dismissed")
	}
	if err := bidiDialogBlocked("click", map[string]any{"tabId": 42.0}); err == nil {
		t.Fatal("expected the tab to be blocked")
	}
	waitUntil(t, "auto-dismiss", func() bool { return len(f.commands("browsingContext.handleUserPrompt")) == 1 })
	if c := f.commands("browsingContext.handleUserPrompt")[0]; c["accept"] != false {
		t.Errorf("auto-dismiss must cancel: %v", c)
	}
	waitUntil(t, "log updated", func() bool {
		dialogMu.Lock()
		defer dialogMu.Unlock()
		return strings.HasPrefix(bidiDialogLogs["ctx-42"][0].Handled, "auto-dismissed after")
	})
}

func TestBiDiBeforeUnloadOfAgentNavigationIsAccepted(t *testing.T) {
	f := withBiDiDialogs(t)
	bidiNavBegin(42)
	f.event("browsingContext.userPromptOpened", map[string]any{"context": "ctx-42", "type": "beforeunload", "message": ""})
	waitUntil(t, "beforeunload accepted", func() bool { return len(f.commands("browsingContext.handleUserPrompt")) == 1 })
	bidiNavEnd(42)
	if c := f.commands("browsingContext.handleUserPrompt")[0]; c["accept"] != true || c["context"] != "ctx-42" {
		t.Errorf("handleUserPrompt = %v", c)
	}
	if bidiPromptCount() != 0 {
		t.Error("the navigation's own beforeunload must not block the tab")
	}
}

func TestBiDiDialogsOffWithoutOwnedSession(t *testing.T) {
	setBiDi(&BiDiClient{})
	defer setBiDi(nil)
	dialogMu.Lock()
	bidiPrompts["ctx-x"] = &bidiPrompt{d: openDialog{Type: "alert"}, entry: &bidiDialogEntry{}}
	dialogMu.Unlock()
	defer forgetBiDiDialogs()
	registerTabContext(77, "ctx-x")
	defer func() {
		contextMapMu.Lock()
		delete(tabToContext, 77)
		delete(contextToTab, "ctx-x")
		contextMapMu.Unlock()
	}()
	if err := bidiDialogBlocked("click", map[string]any{"tabId": 77.0}); err != nil {
		t.Errorf("no owned session, no BiDi refusal: %v", err)
	}
}

func TestIsChromiumTabRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"chrome-ab12:4": true, "Arc-ab12:4": true, "zen-ab12:4": false, "firefox-c3:4": false, "42": false,
	} {
		if got := isChromiumTabRef(ref); got != want {
			t.Errorf("isChromiumTabRef(%q) = %v", ref, got)
		}
	}
}

// BiDi-only (no extension): tabs carry synthetic IDs, and a reload through
// BiDi tracks the navigation under that ID.
func TestBiDiBeforeUnloadOfSyntheticTabNavigationIsAccepted(t *testing.T) {
	f := withBiDiDialogs(t)
	registerTabContext(100042, "ctx-42")
	defer registerTabContext(42, "ctx-42")
	bidiNavBegin(100042)
	f.event("browsingContext.userPromptOpened", map[string]any{"context": "ctx-42", "type": "beforeunload", "message": ""})
	waitUntil(t, "beforeunload accepted", func() bool { return len(f.commands("browsingContext.handleUserPrompt")) == 1 })
	bidiNavEnd(100042)
	if bidiPromptCount() != 0 {
		t.Error("the navigation's own beforeunload must not block the tab")
	}
}
