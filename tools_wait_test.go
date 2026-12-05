package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func callWaitFor(t *testing.T, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := handleWaitFor(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	return res, extractText(t, res)
}

func TestWaitFor_Validation(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"no condition", map[string]any{"tabId": 1.0, "timeoutMs": 100.0}, "at least one condition"},
		{"text and regex", map[string]any{"tabId": 1.0, "text": "a", "textRegex": "b"}, "not both"},
		{"bad state", map[string]any{"tabId": 1.0, "selector": "#x", "state": "gone"}, "state must be"},
		{"state without selector", map[string]any{"tabId": 1.0, "text": "x", "state": "visible"}, "give selector"},
		{"bad readyState", map[string]any{"tabId": 1.0, "readyState": "done"}, "readyState"},
		{"negative idle", map[string]any{"tabId": 1.0, "networkIdleMs": -1.0}, ">= 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, text := callWaitFor(t, tc.args)
			if !res.IsError || !strings.Contains(text, tc.want) {
				t.Fatalf("want error containing %q, got %v %s", tc.want, res.IsError, text)
			}
		})
	}
}

func TestWaitFor_ForwardsAndClampsTimeout(t *testing.T) {
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{"met": true, "elapsedMs": 12}}
	}, func() {
		res, text := callWaitFor(t, map[string]any{
			"tabId": 2.0, "selector": "#dvLoading", "state": "hidden", "networkIdleMs": 500.0,
			"timeoutMs": 999999.0,
		})
		if res.IsError || !strings.Contains(text, `"met":true`) {
			t.Fatalf("unexpected result: %s", text)
		}
	})
	if toInt(got["timeoutMs"]) != waitForMaxTimeoutMs {
		t.Errorf("timeoutMs = %v, want clamp to %d", got["timeoutMs"], waitForMaxTimeoutMs)
	}
	if got["selector"] != "#dvLoading" || got["state"] != "hidden" || toInt(got["networkIdleMs"]) != 500 {
		t.Errorf("conditions not forwarded: %v", got)
	}
}

func TestWaitFor_DefaultTimeout(t *testing.T) {
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{"met": false, "timedOut": true}}
	}, func() {
		res, _ := callWaitFor(t, map[string]any{"tabId": 2.0, "urlRegex": "/checkout/"})
		if res.IsError {
			t.Fatal("a timeout is a result, not an error")
		}
	})
	if toInt(got["timeoutMs"]) != waitForDefaultTimeoutMs {
		t.Errorf("timeoutMs = %v", got["timeoutMs"])
	}
}
