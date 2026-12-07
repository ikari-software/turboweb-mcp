package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func callPageFetch(t *testing.T, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := handlePageFetch(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{Arguments: args},
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	return res, extractText(t, res)
}

func TestPageFetch_Validation(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"no url", map[string]any{"tabId": 1.0}, "url is required"},
		{"two bodies", map[string]any{"tabId": 1.0, "url": "/x", "body": "a", "form": map[string]any{"a": "b"}}, "only one of"},
		{"bad method", map[string]any{"tabId": 1.0, "url": "/x", "method": "BREW"}, "method"},
		{"bad credentials", map[string]any{"tabId": 1.0, "url": "/x", "credentials": "always"}, "credentials"},
		{"bad responseType", map[string]any{"tabId": 1.0, "url": "/x", "responseType": "xml"}, "responseType"},
		{"select without selector", map[string]any{"tabId": 1.0, "url": "/x", "select": map[string]any{}}, "selector"},
		{"formFrom not object", map[string]any{"tabId": 1.0, "formFrom": "#f"}, "formFrom"},
		{"relative saveTo", map[string]any{"tabId": 1.0, "url": "/x", "saveTo": "out.pdf"}, "absolute"},
		{"saveTo missing dir", map[string]any{"tabId": 1.0, "url": "/x", "saveTo": "/nonexistent/turboweb/x.pdf"}, "does not exist"},
		{"saveTo with select", map[string]any{"tabId": 1.0, "url": "/x", "saveTo": "/tmp/x", "select": map[string]any{"selector": "a"}}, "cannot be combined"},
		{"empty batch", map[string]any{"tabId": 1.0, "requests": []any{}}, "non-empty"},
		{"batch item not object", map[string]any{"tabId": 1.0, "requests": []any{"x"}}, "requests[0]"},
		{"batch item no url", map[string]any{"tabId": 1.0, "requests": []any{map[string]any{"method": "GET"}}}, "requests[0]: url"},
		{"batch top-level saveTo", map[string]any{"tabId": 1.0, "saveTo": "/tmp/x", "requests": []any{map[string]any{"url": "/a"}}}, "per item"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, text := callPageFetch(t, tc.args)
			if !res.IsError {
				t.Fatalf("expected error, got %s", text)
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("error %q should contain %q", text, tc.want)
			}
		})
	}
}

func TestPageFetch_BatchTooLarge(t *testing.T) {
	items := make([]any, pageFetchMaxBatch+1)
	for i := range items {
		items[i] = map[string]any{"url": "/a"}
	}
	res, text := callPageFetch(t, map[string]any{"tabId": 1.0, "requests": items})
	if !res.IsError || !strings.Contains(text, "at most") {
		t.Fatalf("expected batch cap error, got %s", text)
	}
}

func TestPageFetch_ForwardsDataOnly(t *testing.T) {
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{"status": 200, "body": "ok"}}
	}, func() {
		res, text := callPageFetch(t, map[string]any{
			"tabId": 3.0, "intent": "fetching", "url": "/Quote/GetDeliveryDays/",
			"formFrom":  map[string]any{"selector": "#orderForm", "overrides": map[string]any{"qty": "10"}},
			"_internal": true,
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}
	})
	if got["url"] != "/Quote/GetDeliveryDays/" {
		t.Errorf("url not forwarded: %v", got)
	}
	if _, ok := got["formFrom"].(map[string]any); !ok {
		t.Errorf("formFrom not forwarded: %v", got)
	}
	if _, ok := got["_internal"]; ok {
		t.Error("reserved _internal must not be forwarded")
	}
	if got["_intent"] != "fetching" {
		t.Errorf("intent should travel as _intent, got %v", got["_intent"])
	}
}

func TestPageFetch_SaveTo(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "datasheet.pdf")
	payload := []byte("%PDF-1.7 fake")
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{
			"status": 200, "ok": true, "contentType": "application/pdf",
			"base64": base64.StdEncoding.EncodeToString(payload), "size": len(payload),
		}}
	}, func() {
		res, text := callPageFetch(t, map[string]any{"tabId": 1.0, "url": "/AN_430.pdf", "saveTo": out})
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(text), &r); err != nil {
			t.Fatalf("parse: %v", err)
		}
		sum := sha256.Sum256(payload)
		if r["sha256"] != hex.EncodeToString(sum[:]) {
			t.Errorf("sha256 = %v", r["sha256"])
		}
		if r["savedTo"] != out {
			t.Errorf("savedTo = %v", r["savedTo"])
		}
		if _, ok := r["base64"]; ok {
			t.Error("base64 body must be dropped from the result")
		}
	})
	if got["responseType"] != "base64" {
		t.Errorf("saveTo must request base64, got %v", got["responseType"])
	}
	if _, ok := got["saveTo"]; ok {
		t.Error("saveTo (a host path) must not be sent to the browser")
	}
	if toInt(got["maxBytes"]) != pageFetchSaveMaxBytes {
		t.Errorf("maxBytes = %v, want the save cap", got["maxBytes"])
	}
	data, err := os.ReadFile(out)
	if err != nil || string(data) != string(payload) {
		t.Fatalf("file not written correctly: %v %q", err, data)
	}
}

func TestPageFetch_SaveToSkipsNon2xx(t *testing.T) {
	out := filepath.Join(t.TempDir(), "x.pdf")
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		return map[string]any{"result": map[string]any{
			"status": 404, "base64": base64.StdEncoding.EncodeToString([]byte("<html>nope")),
		}}
	}, func() {
		_, text := callPageFetch(t, map[string]any{"tabId": 1.0, "url": "/x.pdf", "saveTo": out})
		if !strings.Contains(text, "saveSkipped") {
			t.Errorf("expected saveSkipped, got %s", text)
		}
	})
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("a 404 body must not be written")
	}
}

func TestPageFetch_BatchSavePerItem(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.bin")
	var got map[string]any
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		got, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{
			"count": 2, "failed": 1,
			"results": []any{
				map[string]any{"index": 0, "status": 200, "base64": base64.StdEncoding.EncodeToString([]byte("AAA"))},
				map[string]any{"index": 1, "error": "boom"},
			},
		}}
	}, func() {
		res, text := callPageFetch(t, map[string]any{
			"tabId": 1.0, "credentials": "include", "delayMs": 100.0,
			"requests": []any{
				map[string]any{"url": "/a", "saveTo": a},
				map[string]any{"url": "/b"},
			},
		})
		if res.IsError {
			t.Fatalf("unexpected error: %s", text)
		}
		if !strings.Contains(text, `"savedTo"`) || !strings.Contains(text, "boom") {
			t.Errorf("result should carry savedTo and the item error: %s", text)
		}
	})
	items, _ := got["requests"].([]any)
	if len(items) != 2 {
		t.Fatalf("requests not forwarded: %v", got)
	}
	first, _ := items[0].(map[string]any)
	if first["responseType"] != "base64" || first["saveTo"] != nil {
		t.Errorf("saving item must ask for base64 and drop saveTo: %v", first)
	}
	if b, _ := os.ReadFile(a); string(b) != "AAA" {
		t.Errorf("batch item not saved: %q", b)
	}
}

func TestPageFetchTimeout(t *testing.T) {
	if got := pageFetchTimeout(map[string]any{}, 0); got != pageFetchDefaultTimeoutMs+5000 {
		t.Errorf("single default = %d", got)
	}
	if got := pageFetchTimeout(map[string]any{"timeoutMs": 1000.0, "concurrency": 2.0, "delayMs": 10.0}, 4); got != 1000*2+40+5000 {
		t.Errorf("batch = %d", got)
	}
	if got := pageFetchTimeout(map[string]any{"timeoutMs": 300000.0}, 200); got != pageFetchMaxToolTimeoutMs {
		t.Errorf("cap = %d", got)
	}
}
