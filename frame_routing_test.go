package main

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// reqWith builds a CallToolRequest carrying the given arguments.
func reqWith(args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
}

// --- bidiOrFallback frame routing (46a + turboweb-f34) ---
//
// With BiDi, frame targeting uses the BiDi child-context path. Without BiDi, the
// call now passes THROUGH to the extension, which handles the frame itself: on
// Chrome the cdp_* handlers resolve the element in the frame (all_frames content
// script) and route trusted input to the OOPIF; on Firefox ensureDebugger
// returns an actionable error. So the Go layer no longer refuses cdp_*+frame.

func TestBidiOrFallback_FramePassesThroughToExtensionWithoutBiDi(t *testing.T) {
	setBiDi(nil)
	ranBiDi := false
	withMockBrowser(t, echoHandler, func() {
		h := bidiOrFallback("cdp_click", func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ranBiDi = true
			return textResult("bidi")
		})
		res, err := h(context.Background(), reqWith(map[string]any{
			"frame": "#cross", "selector": "#field",
		}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if ranBiDi {
			t.Fatal("BiDi handler must not run when BiDi is disconnected")
		}
		// The frame call is forwarded to the extension (echoed action), not
		// refused at the Go layer.
		if txt := extractText(t, res); !strings.Contains(txt, "cdp_click") {
			t.Errorf("cdp_click+frame should pass through to the extension, got: %q", txt)
		}
		if txt := extractText(t, res); !strings.Contains(txt, "#cross") {
			t.Errorf("the frame selector should be forwarded to the extension, got: %q", txt)
		}
	})
}

func TestBidiOrFallback_RoutesToBiDiWhenConnected(t *testing.T) {
	setBiDi(&BiDiClient{})
	defer setBiDi(nil)
	ranBiDi := false
	h := bidiOrFallback("cdp_click", func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ranBiDi = true
		return textResult(map[string]any{"ok": true})
	})
	// A frame arg is allowed on the BiDi path — the guard must not fire.
	if _, err := h(context.Background(), reqWith(map[string]any{"frame": "#cross"})); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !ranBiDi {
		t.Fatal("BiDi handler should run when BiDi is connected")
	}
}

func TestBidiOrFallback_FallsBackToExtensionWhenNoFrame(t *testing.T) {
	setBiDi(nil)
	ranBiDi := false
	withMockBrowser(t, echoHandler, func() {
		h := bidiOrFallback("cdp_click", func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ranBiDi = true
			return textResult("bidi")
		})
		res, err := h(context.Background(), reqWith(map[string]any{"x": float64(1), "y": float64(2)}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if ranBiDi {
			t.Fatal("BiDi handler must not run without BiDi")
		}
		// echoHandler echoes the action it received → proves passthrough to the
		// extension for the non-frame, no-BiDi case.
		if txt := extractText(t, res); !strings.Contains(txt, "cdp_click") {
			t.Errorf("expected passthrough to extension action cdp_click, got: %q", txt)
		}
	})
}

// --- handleNavigate routing (46a): frame+fallback vs no-frame ---
//
// (frame+BiDi is exercised only against a live BiDi session — resolveFrameContext
// needs a real socket — so it is left to integration, matching the rest of the
// suite which does not mock the BiDi transport.)

// mcp-go v0.44.1 does not enforce schema Required at the call layer, so the
// frame path must guard an empty url itself rather than dispatch an empty nav.
func TestHandleNavigate_FrameEmptyURLErrors(t *testing.T) {
	setBiDi(nil)
	withMockBrowser(t, echoHandler, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{"frame": "#f"}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "url is required") {
			t.Errorf("empty url on the frame path should error, got: %q", extractText(t, res))
		}
	})
}

func TestHandleNavigate_NoFrameRoutesToNavigate(t *testing.T) {
	setBiDi(nil)
	withMockBrowser(t, echoHandler, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{
			"url": "https://example.com/",
		}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if txt := extractText(t, res); !strings.Contains(txt, `"action":"navigate"`) {
			t.Errorf("no-frame navigate should route the `navigate` action, got: %q", txt)
		}
	})
}

func TestHandleNavigate_FrameFallbackRoutesToNavigateFrame(t *testing.T) {
	setBiDi(nil) // no BiDi → extension fallback (content script sets iframe.src)
	withMockBrowser(t, echoHandler, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{
			"frame": "#top_frame", "url": "https://example.com/inner",
		}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		txt := extractText(t, res)
		if !strings.Contains(txt, "navigate_frame") {
			t.Errorf("frame + no-BiDi should route the `navigate_frame` action, got: %q", txt)
		}
		if !strings.Contains(txt, "#top_frame") {
			t.Errorf("the frame selector should be forwarded to the extension, got: %q", txt)
		}
		if !strings.Contains(txt, "https://example.com/inner") {
			t.Errorf("the url should be forwarded to the extension, got: %q", txt)
		}
	})
}

// --- navigate delta (history back/forward) ---

func TestNavigateDelta_Validation(t *testing.T) {
	cases := []struct {
		args    map[string]any
		want    int
		wantErr string
	}{
		{map[string]any{}, 0, ""},
		{map[string]any{"delta": nil}, 0, ""},
		{map[string]any{"delta": float64(0)}, 0, ""},
		{map[string]any{"delta": float64(-1)}, -1, ""},
		{map[string]any{"delta": float64(1)}, 1, ""},
		{map[string]any{"delta": 1}, 1, ""},
		{map[string]any{"delta": float64(2)}, 0, "-1 (back) or 1 (forward)"},
		{map[string]any{"delta": float64(-3)}, 0, "-1 (back) or 1 (forward)"},
		{map[string]any{"delta": float64(0.5)}, 0, "-1 (back) or 1 (forward)"},
		{map[string]any{"delta": math.NaN()}, 0, "-1 (back) or 1 (forward)"},
		{map[string]any{"delta": math.Inf(1)}, 0, "-1 (back) or 1 (forward)"},
		{map[string]any{"delta": "back"}, 0, "must be a number"},
		// A numeric-looking string is still a string: refuse rather than
		// coerce, so Go and the extension refuse the same inputs.
		{map[string]any{"delta": "1"}, 0, "must be a number"},
		{map[string]any{"delta": int(-1)}, -1, ""},
		{map[string]any{"delta": int(0)}, 0, ""},
		{map[string]any{"delta": json.Number("1")}, 1, ""},
		{map[string]any{"delta": json.Number("2")}, 0, "-1 (back) or 1 (forward)"},
	}
	for _, c := range cases {
		got, err := navigateDelta(c.args)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%v: want error containing %q, got %v", c.args, c.wantErr, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%v: got (%d, %v), want %d", c.args, got, err, c.want)
		}
	}
}

func TestHandleNavigate_DeltaRefusals(t *testing.T) {
	setBiDi(nil)
	cases := []struct {
		args    map[string]any
		wantErr string
	}{
		{map[string]any{"delta": float64(-1), "url": "https://example.com/"}, "not both"},
		{map[string]any{"delta": float64(1), "frame": "#f"}, "drop frame"},
		{map[string]any{"delta": float64(5)}, "-1 (back) or 1 (forward)"},
		{map[string]any{}, "url is required"},
		{map[string]any{"delta": float64(0)}, "url is required"},
	}
	called := false
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		called = true
		return echoHandler(msg)
	}, func() {
		for _, c := range cases {
			res, err := handleNavigate(context.Background(), reqWith(c.args))
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if !res.IsError || !strings.Contains(extractText(t, res), c.wantErr) {
				t.Errorf("%v: want error containing %q, got %q", c.args, c.wantErr, extractText(t, res))
			}
		}
	})
	if called {
		t.Error("a refused navigate must not reach the browser")
	}
}

func TestHandleNavigate_DeltaWithoutBiDiRoutesToExtension(t *testing.T) {
	setBiDi(nil)
	withMockBrowser(t, echoHandler, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{"delta": float64(-1)}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		txt := extractText(t, res)
		if res.IsError || !strings.Contains(txt, `"action":"navigate_history"`) || !strings.Contains(txt, `"delta":-1`) {
			t.Errorf("delta without BiDi should route navigate_history with delta -1, got: %q", txt)
		}
	})
}

// With BiDi driving the tab, delta is one browsingContext.traverseHistory on
// the tab's context — and nothing goes to the extension.
func TestHandleNavigate_DeltaOverBiDiTraversesHistory(t *testing.T) {
	f := withBiDiDialogs(t)
	extensionCalled := false
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		extensionCalled = true
		return echoHandler(msg)
	}, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{"tabId": float64(42), "delta": float64(-1)}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if txt := extractText(t, res); res.IsError || !strings.Contains(txt, `"bidi"`) {
			t.Fatalf("want a bidi traversal result, got %q", txt)
		}
	})
	cmds := f.commands("browsingContext.traverseHistory")
	if len(cmds) != 1 {
		t.Fatalf("want one traverseHistory, got %d", len(cmds))
	}
	if cmds[0]["context"] != "ctx-42" || cmds[0]["delta"] != float64(-1) {
		t.Errorf("traverseHistory params = %v, want context ctx-42 delta -1", cmds[0])
	}
	if extensionCalled {
		t.Error("the BiDi path must not also call the extension")
	}
}

func TestHandleNavigate_DeltaOverBiDiSurfacesNoEntry(t *testing.T) {
	f := withBiDiDialogs(t)
	f.mu.Lock()
	f.reply = func(method string, _ map[string]any) string {
		if method == "browsingContext.traverseHistory" {
			return "no such history entry"
		}
		return ""
	}
	f.mu.Unlock()
	res, err := handleNavigate(context.Background(), reqWith(map[string]any{"tabId": float64(42), "delta": float64(1)}))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !res.IsError || !strings.Contains(extractText(t, res), "no such history entry") {
		t.Errorf("want the BiDi error surfaced, got %q", extractText(t, res))
	}
}

// With BiDi connected but the tab's context unknown, the delta falls back to
// the extension instead of failing: the tab may simply not be BiDi-driven.
func TestHandleNavigate_DeltaBiDiFallbackRoutesToExtension(t *testing.T) {
	withBiDiDialogs(t)
	extensionCalled := false
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		extensionCalled = true
		return echoHandler(msg)
	}, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{"tabId": float64(77), "delta": float64(1)}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		txt := extractText(t, res)
		if res.IsError || !strings.Contains(txt, `"action":"navigate_history"`) {
			t.Fatalf("unknown tab under BiDi should fall back to navigate_history, got: %q", txt)
		}
	})
	if !extensionCalled {
		t.Error("the fallback must reach the extension")
	}
}

// A tab frozen by an open BiDi prompt is refused even though resolveContext
// fails first: the send path re-checks for prompts, and the refusal must
// survive the fallback rather than navigate a frozen tab.
func TestHandleNavigate_DeltaOnPromptFrozenTabIsRefused(t *testing.T) {
	f := withBiDiDialogs(t)
	openPrompt(t, f, "confirm", "Delete this row?", "")
	extensionCalled := false
	withMockBrowser(t, func(msg map[string]any) map[string]any {
		extensionCalled = true
		return echoHandler(msg)
	}, func() {
		res, err := handleNavigate(context.Background(), reqWith(map[string]any{"tabId": float64(42), "delta": float64(-1)}))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "Delete this row?") {
			t.Fatalf("a prompt-frozen tab must be refused naming the dialog, got %q", extractText(t, res))
		}
	})
	if extensionCalled {
		t.Error("a prompt-frozen tab must be refused before the extension is called")
	}
}
