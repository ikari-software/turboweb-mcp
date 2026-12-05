package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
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
