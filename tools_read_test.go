package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// callEcho runs handler against the echo mock browser and returns the
// action and params the extension received.
func callEcho(t *testing.T, handler func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) (string, map[string]any) {
	t.Helper()
	var action string
	var params map[string]any
	withMockBrowser(t, echoHandler, func() {
		result, err := handler(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: args},
		})
		if err != nil {
			t.Fatalf("error: %v", err)
		}
		if result.IsError {
			t.Fatalf("tool error: %s", extractText(t, result))
		}
		var resp struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(extractText(t, result)), &resp); err != nil {
			t.Fatalf("parse: %v", err)
		}
		action, params = resp.Action, resp.Params
	})
	return action, params
}

func TestHandlePageCapabilities_ForwardsTextHead(t *testing.T) {
	action, params := callEcho(t, handlePageCapabilities, map[string]any{"tabId": float64(7), "textHead": float64(600)})
	if action != "page_capabilities" {
		t.Errorf("action = %q, want page_capabilities", action)
	}
	if params["textHead"] != float64(600) {
		t.Errorf("textHead not forwarded: %v", params)
	}
}

func TestHandleFindText_ForwardsSearchOptions(t *testing.T) {
	args := map[string]any{
		"tabId": float64(7), "query": "Stock:\\s*\\d+", "regex": true, "selector": "#main",
		"includeHidden": true, "context": float64(200), "contextLines": float64(2),
	}
	action, params := callEcho(t, handleFindText, args)
	if action != "find_text" {
		t.Errorf("action = %q", action)
	}
	for _, k := range []string{"query", "regex", "selector", "includeHidden", "context", "contextLines"} {
		if params[k] != args[k] {
			t.Errorf("%s = %v, want %v", k, params[k], args[k])
		}
	}
}

func TestHandleExtractText_ForwardsTextFormat(t *testing.T) {
	args := map[string]any{
		"tabId": float64(7), "format": "text", "includeHidden": true,
		"maxChars": float64(5000), "offset": float64(5000),
	}
	action, params := callEcho(t, handleExtractText, args)
	if action != "extract_text" {
		t.Errorf("action = %q", action)
	}
	for _, k := range []string{"format", "includeHidden", "maxChars", "offset"} {
		if params[k] != args[k] {
			t.Errorf("%s = %v, want %v", k, params[k], args[k])
		}
	}
}

func TestHandleReadForm_ForwardsOptions(t *testing.T) {
	args := map[string]any{
		"tabId": float64(7), "selector": "#orderForm", "visibleOnly": true, "includeHidden": true,
		"serialize": true, "includeOptions": false, "errors": false, "frame": "#win_open_ifm",
	}
	action, params := callEcho(t, handleReadForm, args)
	if action != "read_form" {
		t.Errorf("action = %q, want read_form", action)
	}
	for _, k := range []string{"selector", "visibleOnly", "includeHidden", "serialize", "includeOptions", "errors", "frame"} {
		if params[k] != args[k] {
			t.Errorf("%s = %v, want %v", k, params[k], args[k])
		}
	}
}

func TestRegisterReadTools(t *testing.T) {
	s := server.NewMCPServer("test", "1.0.0", server.WithToolCapabilities(false))
	registerReadTools(s)
	tools := s.ListTools()
	want := map[string][]string{
		"read_form":     {"tabId", "intent", "selector", "frame", "serialize"},
		"extract_table": {"tabId", "intent", "selector", "frame", "hasHeader", "rowRegex", "columns"},
	}
	for name, params := range want {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("%s not registered", name)
			continue
		}
		for _, k := range params {
			if _, ok := tool.Tool.InputSchema.Properties[k]; !ok {
				t.Errorf("%s missing param %q", name, k)
			}
		}
	}
}

func TestHandleExtractTable_ForwardsOptions(t *testing.T) {
	args := map[string]any{
		"tabId": float64(7), "selector": "#results", "hasHeader": "Interface Type",
		"rowText": "RGB", "rowRegex": "KSA0M\\d+", "caseSensitive": true, "includeLinks": true,
		"limit": float64(10), "offset": float64(20), "frame": "#f",
	}
	action, params := callEcho(t, handleExtractTable, args)
	if action != "extract_table" {
		t.Errorf("action = %q, want extract_table", action)
	}
	for k, v := range args {
		if k == "tabId" {
			continue
		}
		if params[k] != v {
			t.Errorf("%s = %v, want %v", k, params[k], v)
		}
	}
	args["columns"] = []any{"Part", "Price"}
	_, params = callEcho(t, handleExtractTable, args)
	cols, _ := params["columns"].([]any)
	if len(cols) != 2 || cols[0] != "Part" {
		t.Errorf("columns not forwarded: %v", params["columns"])
	}
}
