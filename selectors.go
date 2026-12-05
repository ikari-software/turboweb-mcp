package main

import (
	"context"
	"fmt"
	"regexp"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// textPseudo matches text-matching pseudo-classes that are not CSS: jQuery's
// :contains() and Playwright's :has-text() / :text(). Agents reach for them
// out of habit; querySelector throws a SyntaxError on them, and the bare
// "is not a valid selector" sent them off writing execute_js instead.
var textPseudo = regexp.MustCompile(`:(contains|has-text|text|text-is|text-matches)\(`)

// selectorArgs are the arguments that take CSS selectors.
var selectorArgs = []string{"selector", "frame"}

// rejectTextPseudo refuses a call whose selector uses a text pseudo-class
// before it reaches the browser, and says how to target by text instead.
func rejectTextPseudo(h server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		checked := map[string]any{}
		for _, name := range selectorArgs {
			checked[name] = args[name]
		}
		// within.selector (shared targeting) is a CSS selector too.
		if w, ok := args["within"].(map[string]any); ok {
			checked["within.selector"] = w["selector"]
		}
		for _, name := range append(selectorArgs, "within.selector") {
			sel, _ := checked[name].(string)
			if m := textPseudo.FindStringSubmatch(sel); m != nil {
				return mcp.NewToolResultError(fmt.Sprintf(
					"%s %q uses :%s(), which is not CSS (it is jQuery/Playwright syntax), so the browser rejects it. "+
						"%s to find an element by its text, call find_text with that text: each match comes back with a CSS "+
						"selector you can pass here. Or select by an attribute, e.g. button[aria-label=\"Submit\"].",
					name, sel, m[1], hintMarker)), nil
			}
		}
		return h(ctx, req)
	}
}
