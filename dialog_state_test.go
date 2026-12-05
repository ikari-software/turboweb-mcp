package main

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDialogBlockedText(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	d := openDialog{Type: "confirm", Message: "Delete this row?", OpenedAt: 1_000_000 - 4000, AutoDismissAt: 1_000_000 + 176000}
	got := dialogBlockedText("chrome-ab12:7", d, now)
	for _, want := range []string{
		`tab chrome-ab12:7 is blocked by a native dialog: confirm("Delete this row?"), open 4s.`,
		`What to do: respond with handle_dialogs {respond:"accept"|"dismiss"}`,
		`{mode:"dismiss"}`,
		"dismissed automatically in 176s",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("message %q\nmissing %q", got, want)
		}
	}
	long := openDialog{Type: "alert", Message: strings.Repeat("é", 300)}
	if got := dialogBlockedText("x:1", long, now); !strings.Contains(got, "…") || strings.Count(got, "é") != 200 {
		t.Errorf("long message not cut at 200 runes: %d", strings.Count(got, "é"))
	}
}

func TestHandleDialogPush_PendingState(t *testing.T) {
	bc := &BrowserConnection{seq: 99, tabIDs: map[int]bool{}}
	defer forgetDialogs(bc)
	if handleDialogPush(bc, []byte(`{"type":"hello"}`)) {
		t.Fatal("non-dialog push claimed")
	}
	if !handleDialogPush(bc, []byte(`{"type":"dialog","tabId":7,"open":true,"dialog":{"type":"prompt","message":"Qty?","defaultValue":"1","openedAt":1,"autoDismissAt":2}}`)) {
		t.Fatal("dialog push not handled")
	}
	d, ok := pendingDialog(bc, 7)
	if !ok || d.Type != "prompt" || d.Message != "Qty?" || d.DefaultValue != "1" {
		t.Fatalf("pending = %+v %v", d, ok)
	}
	if err := dialogBlocked(bc, "get_html", map[string]any{"tabId": 7}); err == nil {
		t.Error("get_html to the blocked tab should be refused")
	}
	if err := dialogBlocked(bc, "get_html", map[string]any{"tabId": 8}); err != nil {
		t.Errorf("another tab is not blocked: %v", err)
	}
	for _, exempt := range []string{"handle_dialogs", "list_tabs", "close_tabs"} {
		if err := dialogBlocked(bc, exempt, map[string]any{"tabId": 7}); err != nil {
			t.Errorf("%s must stay usable: %v", exempt, err)
		}
	}
	handleDialogPush(bc, []byte(`{"type":"dialog","tabId":7,"open":false}`))
	if _, ok := pendingDialog(bc, 7); ok {
		t.Error("closed dialog still pending")
	}
}

// End to end: the extension pushes a dialog over the WebSocket; the daemon
// then refuses calls to that tab without sending them, until it closes.
func TestSendRefusesDialogBlockedTab(t *testing.T) {
	browsersMu.Lock()
	browsers = make(map[*websocket.Conn]*BrowserConnection)
	browsersMu.Unlock()
	srv, wsURL := startTestWSServer(t)
	defer srv.Close()

	var commands atomic.Int32
	conn := connectMockBrowser(t, wsURL, func(msg map[string]any) map[string]any {
		commands.Add(1)
		return map[string]any{"result": map[string]any{"ok": true}}
	})
	defer conn.Close()

	push := func(v map[string]any) {
		b, _ := json.Marshal(v)
		if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
			t.Fatalf("push: %v", err)
		}
	}
	waitFor := func(cond func() bool) {
		deadline := time.Now().Add(2 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatal("condition not reached")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	blocked := func() bool {
		dialogMu.Lock()
		defer dialogMu.Unlock()
		for _, tabs := range openDialogs {
			if _, ok := tabs[7]; ok {
				return true
			}
		}
		return false
	}

	now := time.Now().UnixMilli()
	push(map[string]any{"type": "dialog", "tabId": 7, "open": true, "dialog": map[string]any{
		"type": "confirm", "message": "Delete this row?", "openedAt": now, "autoDismissAt": now + 180000,
	}})
	waitFor(blocked)

	_, err := send("get_html", map[string]any{"tabId": 7.0}, 5000)
	if err == nil || !strings.Contains(err.Error(), `blocked by a native dialog: confirm("Delete this row?")`) {
		t.Fatalf("want dialog refusal, got %v", err)
	}
	if n := commands.Load(); n != 0 {
		t.Errorf("refused call reached the browser (%d commands)", n)
	}
	if _, err := send("handle_dialogs", map[string]any{"tabId": 7.0, "respond": "dismiss"}, 5000); err != nil {
		t.Fatalf("handle_dialogs must pass: %v", err)
	}

	push(map[string]any{"type": "dialog", "tabId": 7, "open": false})
	waitFor(func() bool { return !blocked() })
	if _, err := send("get_html", map[string]any{"tabId": 7.0}, 5000); err != nil {
		t.Fatalf("tab should be usable again: %v", err)
	}
}
