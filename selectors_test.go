package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestRejectTextPseudo(t *testing.T) {
	called := false
	h := rejectTextPseudo(func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		called = true
		return mcp.NewToolResultText("ok"), nil
	})
	call := func(args map[string]any) (*mcp.CallToolResult, bool) {
		called = false
		req := mcp.CallToolRequest{}
		req.Params.Arguments = args
		res, err := h(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res, called
	}

	refused := []map[string]any{
		{"selector": `button:has(> span:contains("Submit"))`},
		{"selector": `a:contains('Next')`},
		{"selector": `button:has-text("Buy")`},
		{"selector": `text=Buy`, "frame": `iframe:text("x")`},
	}
	for _, args := range refused {
		res, reached := call(args)
		if reached || !res.IsError {
			t.Errorf("%v: want refused before the browser, got reached=%v", args, reached)
			continue
		}
		msg := res.Content[0].(mcp.TextContent).Text
		for _, want := range []string{"not CSS", hintMarker, "find_text"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%v: message %q lacks %q", args, msg, want)
			}
		}
	}

	allowed := []map[string]any{
		{"selector": `button[aria-label="Submit"]`},
		{"selector": `div:has(> img) li:nth-of-type(3)`},
		{"selector": `input[placeholder="contains(x)"]`},
		{"selector": `#contains`},
		{},
	}
	for _, args := range allowed {
		if _, reached := call(args); !reached {
			t.Errorf("%v: valid selector was refused", args)
		}
	}
}
