package main

import (
	"context"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// handle_dialogs (turboweb-ai5.8, turboweb-ntb) replaces execute_js snippets
// that overwrote window.alert/confirm to capture messages. Dialogs are
// observed without arming (see background.js and dialog_state.go); this tool
// answers an open one after the fact, sets how later ones are answered, and
// reads the log.

var dialogModes = []string{"record", "accept", "dismiss", "off"}

func registerDialogTools(s *server.MCPServer) {
	addTool(s,
		mcp.NewTool("handle_dialogs",
			mcp.WithDescription(
				"Answer and read native alert/confirm/prompt dialogs. You do not need to arm anything first: "+
					"dialogs on any tab you work in are observed. On Chrome an unanswered dialog stays open and freezes the "+
					"page, so every call to that tab fails at once with an error naming the dialog — answer it here with "+
					"respond (accept/dismiss, plus promptText for a prompt) or by setting a mode. If nobody answers, it is "+
					"dismissed automatically after autoDismissMs (default 180000 = 3 min) so the tab recovers. "+
					"Modes, applied to the open dialog and every later one on the tab: record (log and close; alerts "+
					"acknowledged, confirm/prompt cancelled so nothing is agreed to for the user), accept (OK; prompts get "+
					"promptText or their default), dismiss (Cancel), off (leave them to the human; an open one still blocks "+
					"and is reported). Call with no arguments to read the log and the pending dialog. "+
					"Returns {mode, via, pending, answered, dialogs:[{type, message, defaultValue, url, ts, handled, response, deferred}]}. "+
					"via is cdp on Chrome (every frame, page-load dialogs, beforeunload) or page elsewhere: there a bundled "+
					"script in the page answers each dialog as it opens (unarmed: alert acknowledged, confirm/prompt "+
					"cancelled, marked deferred) so the page never blocks; set a mode to choose later answers. The page "+
					"backend misses beforeunload and dialogs raised during a reload before it is back.",
			),
			mcp.WithString("mode", mcp.Description("record | accept | dismiss | off: how this tab's dialogs are answered from now on, including one already open"),
				mcp.Enum(dialogModes...)),
			mcp.WithString("respond", mcp.Description("Answer only the dialog open now, without setting a mode: accept or dismiss"),
				mcp.Enum("accept", "dismiss")),
			mcp.WithString("promptText", mcp.Description("Answer for a prompt() when accepting (default: the prompt's own default value)")),
			mcp.WithNumber("autoDismissMs", mcp.Description("How long an unanswered dialog may block a tab before it is dismissed automatically (default 180000, min 5000, max 1800000; applies to all tabs)")),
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
	if r := toString(args["respond"]); r != "" && r != "accept" && r != "dismiss" {
		return mcp.NewToolResultError("respond must be accept or dismiss"), nil
	}
	if v, ok := args["autoDismissMs"]; ok && v != nil {
		if ms := toFloat(v); ms < 5000 || ms > 1800000 {
			return mcp.NewToolResultError("autoDismissMs must be between 5000 and 1800000"), nil
		}
	}
	raw, err := send("handle_dialogs", rawArgs(args))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}
