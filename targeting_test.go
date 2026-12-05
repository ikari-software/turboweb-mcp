package main

import (
	"context"
	"slices"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// The element tools all declare the shared targeting parameters, and the
// selector becomes optional where text/within can stand in for it.
func TestTargetingParamsDeclared(t *testing.T) {
	s := server.NewMCPServer("test", "1.0.0", server.WithToolCapabilities(false))
	registerAllTools(s)

	cases := []struct {
		tool, text, regex string
		selectorRequired  bool
	}{
		{"click", "text", "textRegex", false},
		{"fill_input", "text", "textRegex", false},
		{"query_elements", "text", "textRegex", false},
		{"type_text", "targetText", "targetTextRegex", false},
	}
	for _, c := range cases {
		st := s.GetTool(c.tool)
		if st == nil {
			t.Fatalf("%s not registered", c.tool)
		}
		props := st.Tool.InputSchema.Properties
		for _, p := range []string{c.text, c.regex, "visibleOnly", "nth", "within", "selector"} {
			if _, ok := props[p]; !ok {
				t.Errorf("%s: missing param %q", c.tool, p)
			}
		}
		if got := slices.Contains(st.Tool.InputSchema.Required, "selector"); got != c.selectorRequired {
			t.Errorf("%s: selector required = %v, want %v", c.tool, got, c.selectorRequired)
		}
		within, _ := props["within"].(map[string]any)
		wp, _ := within["properties"].(map[string]any)
		for _, p := range []string{"selector", "text", "textRegex"} {
			if _, ok := wp[p]; !ok {
				t.Errorf("%s: within lacks %q", c.tool, p)
			}
		}
	}
	// type_text keeps `text` as the text to type.
	if !slices.Contains(s.GetTool("type_text").Tool.InputSchema.Required, "text") {
		t.Error("type_text: text should stay required")
	}
}

// within.selector is CSS too, so jQuery's :contains() is refused there as well.
func TestRejectTextPseudoInWithin(t *testing.T) {
	reached := false
	h := rejectTextPseudo(func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		reached = true
		return mcp.NewToolResultText("ok"), nil
	})
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"within": map[string]any{"selector": `tr:contains("X")`}}
	res, _ := h(context.Background(), req)
	if reached || !res.IsError {
		t.Fatal("within.selector with :contains() should be refused before the browser")
	}
	req.Params.Arguments = map[string]any{"within": map[string]any{"selector": "tr", "text": "X"}}
	if _, _ = h(context.Background(), req); !reached {
		t.Fatal("valid within was refused")
	}
}

// fill_input can pick a <select> option by text, so value is no longer
// required, and blur is declared (turboweb-ai5.11).
func TestFillInputSelectParams(t *testing.T) {
	s := server.NewMCPServer("test", "1.0.0", server.WithToolCapabilities(false))
	registerAllTools(s)
	st := s.GetTool("fill_input")
	for _, p := range []string{"optionText", "optionRegex", "blur", "value"} {
		if _, ok := st.Tool.InputSchema.Properties[p]; !ok {
			t.Errorf("fill_input: missing param %q", p)
		}
	}
	if slices.Contains(st.Tool.InputSchema.Required, "value") {
		t.Error("fill_input: value should be optional when optionText/optionRegex is given")
	}
}
