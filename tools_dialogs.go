package main

import (
	"context"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// handle_dialogs (turboweb-ai5.8) replaces execute_js snippets that
// overwrote window.alert/confirm to capture messages (and later restored
// them through a hidden iframe). It is also the UI route for reading a
// site's validation alerts after a click.

var dialogModes = []string{"record", "accept", "dismiss", "off"}

func registerDialogTools(s *server.MCPServer) {
	addTool(s,
		mcp.NewTool("handle_dialogs",
			mcp.WithDescription(
				"Stop alert/confirm/prompt dialogs from blocking the tab, and read what they said. "+
					"Set a mode once per tab, then act (click Submit, etc.) and call again without mode to read the log. "+
					"Modes: record (log and close; alerts are acknowledged, confirm/prompt are cancelled so nothing is "+
					"agreed to for the user), accept (OK; prompts get promptText or their default), dismiss (Cancel), off. "+
					"Returns {mode, via, dialogs:[{type, message, defaultValue, url, ts, handled, response}]}. "+
					"via is cdp on Chrome (catches every frame, page-load dialogs and beforeunload) or page elsewhere "+
					"(a bundled script in the page, re-applied after navigation; misses beforeunload and dialogs raised "+
					"before it is back).",
			),
			mcp.WithString("mode", mcp.Description("record | accept | dismiss | off. Omit to just read the log."),
				mcp.Enum(dialogModes...)),
			mcp.WithString("promptText", mcp.Description("Answer for prompt() dialogs in accept mode (default: the prompt's own default value)")),
			mcp.WithBoolean("clear", mcp.Description("Empty the log after returning it")),
			tabIDParam(),
		),
		handleHandleDialogs,
	)
}

func handleHandleDialogs(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	if m := toString(args["mode"]); m != "" && !slices.Contains(dialogModes, m) {
		return mcp.NewToolResultError("mode must be one of record, accept, dismiss, off"), nil
	}
	raw, err := send("handle_dialogs", rawArgs(args))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}
