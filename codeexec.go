package main

// Code execution is optional per browser. The extension build published on
// addons.mozilla.org leaves out everything that runs code strings sent by the
// server, because AMO's policy forbids running code that is not in the
// package. Each extension says what it can do in its hello (caps); this file
// turns that into two behaviours:
//
//   - hiding: when every connected extension lacks code execution, the code
//     tools drop out of tools/list, so an agent in a Firefox/Zen session never
//     sees a tool it cannot use;
//   - refusing: when browsers differ (Chrome can, Zen cannot), the tools stay
//     listed and a call aimed at a browser that cannot run code is refused in
//     sendTo with the tools to use instead.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// capEval is the hello capability for running code strings in the page.
const capEval = "eval"

// codeActions are the extension actions that run code strings.
var codeActions = map[string]bool{
	"execute_js":    true,
	"adapt_script":  true,
	"inject_script": true,
}

// codeTools are the MCP tools hidden when no connected browser can run code.
// run_tool executes a saved snippet through execute_js, so the custom-tool
// family goes with it.
var codeTools = map[string]bool{
	"execute_js":        true,
	"adapt_script":      true,
	"create_tool":       true,
	"run_tool":          true,
	"list_custom_tools": true,
	"delete_tool":       true,
}

// codeExecAlternatives is the guidance given when code execution is refused.
var codeExecAlternatives = "read with extract_text or find_text (regex, context, hidden text, paging), " +
	"query_elements, inspect, get_html, read_form, extract_table, page_yaml or get_storage; " +
	"act with click, type_text, fill_input (option text, events), scroll, set_input_files, " +
	"drag_drop_file, navigate or the cdp_* tools; " +
	"fetch with page_fetch, wait with wait_for, dialogs with handle_dialogs"

// canRunCode reports whether this browser's extension can run code strings.
// Extensions that predate caps (no caps field in the hello) could all do it.
func (b *BrowserConnection) canRunCode() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.capsKnown || slices.Contains(b.caps, capEval)
}

// errNoCodeExec is the refusal for a code action sent to a browser whose
// extension cannot run code.
func errNoCodeExec(browser, action string) error {
	if browser == "" {
		browser = "this browser"
	}
	return fmt.Errorf("%s is not available in %s: its TurboWeb extension is the addons.mozilla.org build, "+
		"which does not run code sent by the server. What to do: %s",
		action, browser, codeExecAlternatives)
}

// --- Tool-list visibility (MCP process side) ---

// codeExecState caches whether code tools should be listed, so tools/list
// does not ask the daemon every time.
var codeExecState struct {
	sync.Mutex
	visible bool
	checked time.Time
}

const codeExecTTL = 5 * time.Second

// codeToolsVisible reports whether the code tools belong in tools/list. They
// are hidden only when at least one extension is connected and none of them
// can run code: with nothing connected yet, or the daemon unreachable, the
// list stays as it always was.
func codeToolsVisible() bool {
	codeExecState.Lock()
	if time.Since(codeExecState.checked) < codeExecTTL {
		v := codeExecState.visible
		codeExecState.Unlock()
		return v
	}
	codeExecState.Unlock()

	v := queryCodeToolsVisible()

	codeExecState.Lock()
	codeExecState.visible = v
	codeExecState.checked = time.Now()
	codeExecState.Unlock()
	return v
}

func queryCodeToolsVisible() bool {
	raw, err := send("connection_status", nil, 1500)
	if err != nil {
		return true
	}
	return codeToolsVisibleFromStatus(raw)
}

// codeToolsVisibleFromStatus decides visibility from a connection_status
// payload.
func codeToolsVisibleFromStatus(raw json.RawMessage) bool {
	var st struct {
		Extensions []extensionInfo `json:"extensions"`
	}
	if json.Unmarshal(raw, &st) != nil || len(st.Extensions) == 0 {
		return true
	}
	for _, e := range st.Extensions {
		if e.CanRunCode {
			return true
		}
	}
	return false
}

// codeToolFilter hides the code tools from tools/list when no connected
// browser can run code. mcp-go also runs filters on tools/call with just the
// requested tool; that call is let through so the handler can refuse with
// guidance instead of a bare "tool not found" for a client with a stale list.
func codeToolFilter(_ context.Context, tools []mcp.Tool) []mcp.Tool {
	if len(tools) <= 1 || codeToolsVisible() {
		return tools
	}
	out := tools[:0:0]
	for _, t := range tools {
		if !codeTools[t.Name] {
			out = append(out, t)
		}
	}
	return out
}

// mcpServer is set in main so browser changes can notify MCP clients.
var mcpServer *server.MCPServer

// browsersChanged re-checks visibility after a browser connects, says hello
// or disconnects, and tells MCP clients to re-list tools if it flipped.
func browsersChanged() {
	codeExecState.Lock()
	prev, had := codeExecState.visible, !codeExecState.checked.IsZero()
	codeExecState.checked = time.Time{}
	codeExecState.Unlock()

	now := codeToolsVisible()
	if mcpServer != nil && (!had || now != prev) {
		mcpServer.SendNotificationToAllClients(mcp.MethodNotificationToolsListChanged, nil)
	}
}
