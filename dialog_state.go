package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Open native dialogs, per browser and tab (turboweb-ntb). The extension
// pushes {"type":"dialog","tabId":N,"open":bool,"dialog":{...}} when a dialog
// opens on a tab nobody armed handle_dialogs for, and again when it closes.
// While one is open the page's main thread is frozen, so sendTo refuses every
// page-touching call to that tab at once with a message naming the dialog,
// instead of letting it hang until the bridge times out.

type openDialog struct {
	Type          string `json:"type"`
	Message       string `json:"message"`
	DefaultValue  string `json:"defaultValue,omitempty"`
	URL           string `json:"url,omitempty"`
	OpenedAt      int64  `json:"openedAt"`      // epoch ms
	AutoDismissAt int64  `json:"autoDismissAt"` // epoch ms; the extension dismisses it then
}

var (
	dialogMu    sync.Mutex
	openDialogs = map[*BrowserConnection]map[int]openDialog{}
)

// Calls that never touch the page stay usable while it is blocked:
// handle_dialogs is how the agent answers, the rest manage tabs.
var dialogExemptActions = map[string]bool{
	"handle_dialogs": true, "list_tabs": true, "open_tab": true, "close_tabs": true,
	"move_tabs": true, "group_tabs": true, "ungroup_tabs": true,
	"approval_state": true, "approve_agent": true,
}

// handleDialogPush records a "dialog" push from bc. It reports whether the
// message was one, so the read loop can move on.
func handleDialogPush(bc *BrowserConnection, message []byte) bool {
	var push struct {
		Type   string      `json:"type"`
		TabID  int         `json:"tabId"`
		Open   bool        `json:"open"`
		Dialog *openDialog `json:"dialog"`
	}
	if json.Unmarshal(message, &push) != nil || push.Type != "dialog" {
		return false
	}
	dialogMu.Lock()
	defer dialogMu.Unlock()
	tabs := openDialogs[bc]
	if push.Open && push.Dialog != nil {
		if tabs == nil {
			tabs = map[int]openDialog{}
			openDialogs[bc] = tabs
		}
		tabs[push.TabID] = *push.Dialog
	} else if tabs != nil {
		delete(tabs, push.TabID)
		if len(tabs) == 0 {
			delete(openDialogs, bc)
		}
	}
	return true
}

// forgetDialogs drops a disconnected browser's dialog state.
func forgetDialogs(bc *BrowserConnection) {
	dialogMu.Lock()
	delete(openDialogs, bc)
	dialogMu.Unlock()
}

func pendingDialog(bc *BrowserConnection, tabID int) (openDialog, bool) {
	dialogMu.Lock()
	defer dialogMu.Unlock()
	d, ok := openDialogs[bc][tabID]
	return d, ok
}

// dialogBlocked returns the refusal for a call to a tab frozen by a dialog,
// or nil. The wording matches the extension's own refusal.
func dialogBlocked(bc *BrowserConnection, action string, params map[string]any) error {
	if dialogExemptActions[action] {
		return nil
	}
	raw, ok := params["tabId"]
	if !ok || raw == nil {
		return nil
	}
	tabID := toInt(raw)
	if s, isStr := raw.(string); isStr {
		tabID, _ = strconv.Atoi(s)
	}
	d, ok := pendingDialog(bc, tabID)
	if !ok {
		return nil
	}
	return fmt.Errorf("%s", dialogBlockedText(bc.tabRef(tabID), d, time.Now()))
}

func dialogBlockedText(tabRef string, d openDialog, now time.Time) string {
	msg := d.Message
	if len([]rune(msg)) > 200 {
		msg = string([]rune(msg)[:200]) + "…"
	}
	quoted, _ := json.Marshal(msg)
	nowMs := now.UnixMilli()
	open := max(0, (nowMs-d.OpenedAt)/1000)
	left := max(0, (d.AutoDismissAt-nowMs)/1000)
	return fmt.Sprintf("tab %s is blocked by a native dialog: %s(%s), open %ds. "+
		"What to do: respond with handle_dialogs {respond:\"accept\"|\"dismiss\"} (add promptText for a prompt), "+
		"or set a mode such as {mode:\"dismiss\"} to answer it and later dialogs. "+
		"Unanswered, it is dismissed automatically in %ds.",
		tabRef, d.Type, quoted, open, left)
}
