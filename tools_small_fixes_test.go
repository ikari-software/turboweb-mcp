package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// turboweb-ai5.14: empty execute_js code is refused before reaching the browser.
func TestRequireCode_RejectsEmptyAndBlank(t *testing.T) {
	h := requireCode("execute_js")
	for _, code := range []any{nil, "", "   \n\t"} {
		args := map[string]any{"tabId": 1}
		if code != nil {
			args["code"] = code
		}
		res, err := h(context.Background(), reqWith(args))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "code is empty") {
			t.Errorf("code=%q: want empty-code error, got %q", code, extractText(t, res))
		}
	}
}

func TestRequireCode_PassesNonEmptyThrough(t *testing.T) {
	withMockBrowser(t, echoHandler, func() {
		res, err := requireCode("execute_js")(context.Background(), reqWith(map[string]any{"code": "return 1", "tabId": 1}))
		if err != nil || res.IsError {
			t.Fatalf("err=%v res=%v", err, extractText(t, res))
		}
		if !strings.Contains(extractText(t, res), "execute_js") {
			t.Errorf("not forwarded: %s", extractText(t, res))
		}
	})
}

func TestHandleWakeTab_ForwardsBringToFront(t *testing.T) {
	withMockBrowser(t, echoHandler, func() {
		res, err := handleWakeTab(context.Background(), reqWith(map[string]any{"tabId": 4, "bringToFront": true}))
		if err != nil || res.IsError {
			t.Fatalf("err=%v res=%v", err, extractText(t, res))
		}
		var got struct {
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		if got.Params["bringToFront"] != true {
			t.Errorf("bringToFront not forwarded: %v", got.Params)
		}
	})
}
