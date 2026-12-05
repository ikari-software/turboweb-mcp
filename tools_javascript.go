package main

import (
	"context"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func registerJsTools(s *server.MCPServer) {
	// --- execute_js ---
	addTool(s,
		mcp.NewTool("execute_js",
			mcp.WithDescription("Execute JavaScript in the page's MAIN world (not isolated). Full access to page globals, frameworks (React, Vue, etc.), and APIs. Returns the result. Code is auto-wrapped in a function, so bare `return` statements work. "+
				"Use a dedicated tool when one fits: open_tab (not window.open) and navigate (not location.href=) to load URLs, "+
				"extract_text / find_text / query_elements to read, click / fill_input / type_text to act, set_input_files for uploads, "+
				"capture_page to archive a page. Those work in the Firefox store build, which has no execute_js."),
			mcp.WithString("code", mcp.Required(), mcp.Description("JavaScript code to execute (must not be empty). `return` works without needing an IIFE wrapper.")),
			tabIDParam(),
		),
		requireCode("execute_js"),
	)

	// --- adapt_script ---
	addTool(s,
		mcp.NewTool("adapt_script",
			mcp.WithDescription("Inject and run a custom script in the page's MAIN world. Use persist=true to keep it running (e.g., MutationObservers, event listeners). Use persist=false to run once and get the result. This is the TURBO power tool — write task-specific scripts that automate work on the page."),
			mcp.WithString("code", mcp.Required(), mcp.Description("JavaScript code to inject. For persist=false, return a value. For persist=true, set up observers/listeners.")),
			mcp.WithBoolean("persist", mcp.Description("Keep script in page (default false)")),
			tabIDParam(),
		),
		requireCode("adapt_script"),
	)
}

// requireCode rejects a missing or blank `code` before anything reaches the
// browser: an empty snippet can only return undefined, and agents did send
// four of them (usage analysis, turboweb-ai5.14).
func requireCode(action string) server.ToolHandlerFunc {
	next := passThrough(action)
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if strings.TrimSpace(toString(req.GetArguments()["code"])) == "" {
			return mcp.NewToolResultError(action + ": code is empty. Pass the JavaScript to run, e.g. \"return document.title\"."), nil
		}
		return next(ctx, req)
	}
}
