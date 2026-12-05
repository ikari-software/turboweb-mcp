package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestHandleDialogs_RejectsBadMode(t *testing.T) {
	res, _ := handleHandleDialogs(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: map[string]any{"tabId": 1.0, "mode": "ignore"}},
	})
	if !res.IsError || !strings.Contains(extractText(t, res), "mode must be") {
		t.Fatalf("expected mode error, got %s", extractText(t, res))
	}
}

func TestHandleDialogs_Forwards(t *testing.T) {
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		if msg["action"] != "handle_dialogs" {
			t.Errorf("action = %v", msg["action"])
		}
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{"mode": "accept", "via": "cdp", "dialogs": []any{}}}
	}, func() {
		res, err := handleHandleDialogs(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]any{
				"tabId": 5.0, "mode": "accept", "promptText": "42", "clear": true,
			}},
		})
		if err != nil || res.IsError {
			t.Fatalf("unexpected error: %v %s", err, extractText(t, res))
		}
	})
	if got["mode"] != "accept" || got["promptText"] != "42" || got["clear"] != true {
		t.Errorf("params not forwarded: %v", got)
	}
}

func TestHandleDialogs_ReadOnlyWithoutMode(t *testing.T) {
	withMockBrowser(t, echoHandler, func() {
		res, _ := handleHandleDialogs(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]any{"tabId": 5.0}},
		})
		if res.IsError {
			t.Fatalf("reading the log needs no mode: %s", extractText(t, res))
		}
	})
}
