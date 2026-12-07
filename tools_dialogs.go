package main

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// handle_dialogs (turboweb-ai5.8, turboweb-ntb, turboweb-dak) replaces
// execute_js snippets that overwrote window.alert/confirm to capture messages.
// Dialogs are observed without arming (see background.js, dialog_state.go
// and, for Firefox over BiDi, bidi_dialogs.go); this tool answers an open one
// after the fact, sets how later ones are answered, and reads the log.

var dialogModes = []string{"record", "accept", "dismiss", "off"}

func registerDialogTools(s *server.MCPServer) {
	addTool(s,
		mcp.NewTool("handle_dialogs",
			mcp.WithDescription(
				"Answer and read native alert/confirm/prompt/beforeunload dialogs. You do not need to arm anything first: "+
					"dialogs on any tab you work in are observed. An unanswered dialog stays open and freezes the page, so "+
					"every call to that tab fails at once with an error naming the dialog — answer it here with respond "+
					"(accept/dismiss, plus promptText for a prompt) or by setting a mode. If nobody answers, it is dismissed "+
					"automatically after autoDismissMs (default 180000 = 3 min) so the tab recovers. "+
					"Modes, applied to the open dialog and every later one on the tab: record (log and close; alerts "+
					"acknowledged, confirm/prompt cancelled so nothing is agreed to for the user), accept (OK; prompts get "+
					"promptText or their default), dismiss (Cancel), off (leave them to the human; an open one still blocks "+
					"and is reported). Call with no arguments to read the log and the pending dialog. "+
					"Returns {mode, via, pending, answered, bidi, dialogs:[{type, message, defaultValue, url, ts, handled, response, deferred, via}]}. "+
					"Backends: on Chrome via is cdp (every frame, page-load dialogs, beforeunload). On Firefox/Zen connected "+
					"with connect_bidi (bidi:true), dialogs are left open for whoever should answer them: a human's confirm "+
					"opens on screen for the human, you see it (entries with via:\"bidi\", beforeunload and reload-time "+
					"dialogs included), calls to the tab fail fast, and respond answers it; its autoDismissMs countdown starts "+
					"when you first meet it, and the beforeunload of your own navigate/page_reload is accepted for you. "+
					"Otherwise on Firefox via is page: a bundled script answers dialogs only while one of your calls to the tab "+
					"is running (plus 2s after) so the page never freezes under you (unarmed: alert acknowledged, "+
					"confirm/prompt cancelled, marked deferred; set a mode to choose); outside your calls dialogs are native "+
					"and the human's. Without BiDi, Firefox dialogs are not reported while they are open.",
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
		ms := toFloat(v)
		if ms < 5000 || ms > 1800000 {
			return mcp.NewToolResultError("autoDismissMs must be between 5000 and 1800000"), nil
		}
		setBiDiAutoDismissMs(int64(ms))
	}

	// Firefox/Zen over BiDi (turboweb-dak): a prompt the extension cannot see
	// is answered here with browsingContext.handleUserPrompt.
	rep, err := bidiHandleDialogs(args)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if rep != nil && rep.Pending != nil {
		// The page is frozen: the extension could not reach it. Answer from
		// what BiDi knows.
		return textResult(mergeBiDiDialogs(map[string]any{
			"tabId": args["tabId"], "via": "bidi", "autoDismissMs": getBiDiAutoDismissMs(),
			"note": "The page is frozen until this dialog is answered: call handle_dialogs with respond (or a mode other than off).",
		}, rep))
	}
	fwd := rawArgs(args)
	if rep != nil && rep.Answered != nil {
		delete(fwd, "respond") // answered: the extension must not report "nothing open"
	}
	raw, err := send("handle_dialogs", fwd)
	if err != nil {
		if rep != nil {
			return textResult(mergeBiDiDialogs(map[string]any{"tabId": args["tabId"], "via": "bidi"}, rep))
		}
		return mcp.NewToolResultError(err.Error()), nil
	}
	if rep == nil {
		return mcp.NewToolResultText(string(raw)), nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return mcp.NewToolResultText(string(raw)), nil
	}
	return textResult(mergeBiDiDialogs(out, rep))
}
