package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestRequireExpectedURL(t *testing.T) {
	orig := tabURLLookup
	t.Cleanup(func() { tabURLLookup = orig })

	var looked []any
	url, lookupErr := "https://www.cpcwiki.eu/index.php/Main_Page", error(nil)
	tabURLLookup = func(tabID any) (string, error) {
		looked = append(looked, tabID)
		return url, lookupErr
	}

	reached := false
	h := requireExpectedURL("click", func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		reached = true
		return mcp.NewToolResultText("ok"), nil
	})
	call := func(args map[string]any) (*mcp.CallToolResult, bool) {
		reached = false
		req := mcp.CallToolRequest{}
		req.Params.Arguments = args
		res, err := h(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res, reached
	}
	msg := func(r *mcp.CallToolResult) string { return r.Content[0].(mcp.TextContent).Text }

	// No guard: no lookup, the call runs.
	if _, ok := call(map[string]any{"tabId": "zen-1:4"}); !ok || len(looked) != 0 {
		t.Fatalf("without expectUrl the call should run without a lookup (reached=%v, lookups=%d)", ok, len(looked))
	}

	// Matching URL: runs, and the lookup got the tab ref.
	if _, ok := call(map[string]any{"tabId": "zen-1:4", "expectUrl": `^https://www\.cpcwiki\.eu/`}); !ok {
		t.Fatal("matching URL was refused")
	}
	if looked[0] != "zen-1:4" {
		t.Errorf("lookup got tabId %v", looked[0])
	}

	// Mismatch: refused, names the actual URL, handler never runs.
	res, ok := call(map[string]any{"tabId": "zen-1:4", "expectUrl": `pcbway\.com`})
	if ok || !res.IsError {
		t.Fatal("mismatched URL should be refused before the handler")
	}
	for _, want := range []string{"Refused click", url, `pcbway\\.com`, "Nothing was done"} {
		if !strings.Contains(msg(res), want) {
			t.Errorf("refusal %q lacks %q", msg(res), want)
		}
	}

	// Invalid regex: refused with the reason.
	res, ok = call(map[string]any{"tabId": 1, "expectUrl": `(?<=x)`})
	if ok || !strings.Contains(msg(res), "not a valid regular expression") {
		t.Errorf("bad regex: reached=%v msg=%q", ok, msg(res))
	}

	// Lookup failure: refused rather than run unguarded.
	lookupErr = errors.New("tab closed")
	res, ok = call(map[string]any{"tabId": 1, "expectUrl": "x"})
	if ok || !strings.Contains(msg(res), "tab closed") {
		t.Errorf("lookup error: reached=%v msg=%q", ok, msg(res))
	}
}

// Every tab-scoped tool gets the optional expectUrl parameter, and no other
// tool does.
func TestExpectURLOnTabTools(t *testing.T) {
	s := server.NewMCPServer("test", "1.0.0", server.WithToolCapabilities(false))
	registerAllTools(s)
	n := 0
	for name, st := range s.ListTools() {
		props := st.Tool.InputSchema.Properties
		_, hasTab := props["tabId"]
		_, hasExpect := props[expectURLParamName]
		if hasTab != hasExpect {
			t.Errorf("%s: tabId=%v but expectUrl=%v", name, hasTab, hasExpect)
		}
		if hasExpect {
			n++
			if slices.Contains(st.Tool.InputSchema.Required, expectURLParamName) {
				t.Errorf("%s: expectUrl must stay optional", name)
			}
		}
	}
	if n == 0 {
		t.Fatal("no tool got expectUrl")
	}
}
