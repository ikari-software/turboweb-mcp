package main

import (
	"context"
	"slices"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// wait_for (turboweb-ai5.5) replaces the sleeps agents embedded in execute_js
// (2.5–25 s setTimeouts, "poll until the spinner is gone" loops). The
// extension polls fixed checks driven by these data fields.

const (
	waitForDefaultTimeoutMs = 10000
	waitForMaxTimeoutMs     = 120000
)

var (
	waitForStates      = []string{"attached", "detached", "visible", "hidden"}
	waitForReadyStates = []string{"loading", "interactive", "complete"}
)

func registerWaitTools(s *server.MCPServer) {
	addTool(s,
		mcp.NewTool("wait_for",
			mcp.WithDescription(
				"Wait until the page reaches a state, instead of sleeping. Give one or more conditions; "+
					"the call returns as soon as ALL of them hold at once, or when timeoutMs passes. "+
					"selector + state: an element is attached/detached/visible/hidden (default visible). "+
					"text / textRegex: with a selector, only elements whose text matches count; alone, the page text must match. "+
					"urlRegex: the tab URL matches (survives navigations). readyState: document reached loading/interactive/complete. "+
					"networkIdleMs: no request has finished for that long, counted from the start of the wait "+
					"(requests still in flight are not visible, so pair it with a selector or text for the result you expect). "+
					"Returns {met, timedOut, elapsedMs, url, ...per-condition status, element}. A timeout is not an error: "+
					"read met and the per-condition status to see what never happened.",
			),
			mcp.WithString("selector", mcp.Description("CSS selector to wait on")),
			mcp.WithString("state", mcp.Description("Selector state to wait for (default visible). hidden is also met when nothing matches."),
				mcp.Enum(waitForStates...)),
			mcp.WithString("text", mcp.Description("Substring (case-sensitive) to wait for: in an element matching selector, or anywhere in the page")),
			mcp.WithString("textRegex", mcp.Description("Regex to wait for instead of text, as \"pattern\" or \"/pattern/flags\" (e.g. \"/in stock/i\")")),
			mcp.WithString("urlRegex", mcp.Description("Regex the tab URL must match, as \"pattern\" or \"/pattern/flags\"")),
			mcp.WithString("readyState", mcp.Description("Minimum document.readyState"),
				mcp.Enum(waitForReadyStates...)),
			mcp.WithNumber("networkIdleMs", mcp.Description("Require no request to have finished for this many ms (e.g. 500)")),
			mcp.WithNumber("timeoutMs", mcp.Description("Give up after this many ms (default 10000, max 120000)")),
			mcp.WithNumber("pollMs", mcp.Description("Check interval in ms (default 250, min 50)")),
			tabIDParam(),
			frameOpt(),
		),
		handleWaitFor,
	)
}

func handleWaitFor(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	has := func(k string) bool { v, ok := args[k]; return ok && v != nil && toString(v) != "" }
	if !has("selector") && !has("text") && !has("textRegex") && !has("urlRegex") && !has("readyState") && !has("networkIdleMs") {
		return mcp.NewToolResultError("wait_for needs at least one condition: selector, text, textRegex, urlRegex, readyState or networkIdleMs"), nil
	}
	if has("text") && has("textRegex") {
		return mcp.NewToolResultError("give text or textRegex, not both"), nil
	}
	if st := toString(args["state"]); st != "" {
		if !slices.Contains(waitForStates, st) {
			return mcp.NewToolResultError("state must be one of attached, detached, visible, hidden"), nil
		}
		if !has("selector") {
			return mcp.NewToolResultError("state applies to a selector; give selector too"), nil
		}
	}
	if rs := toString(args["readyState"]); rs != "" && !slices.Contains(waitForReadyStates, rs) {
		return mcp.NewToolResultError("readyState must be one of loading, interactive, complete"), nil
	}
	if has("networkIdleMs") && toFloat(args["networkIdleMs"]) < 0 {
		return mcp.NewToolResultError("networkIdleMs must be >= 0"), nil
	}
	timeout := getInt(args, "timeoutMs", waitForDefaultTimeoutMs)
	if timeout < 0 {
		timeout = 0
	}
	if timeout > waitForMaxTimeoutMs {
		timeout = waitForMaxTimeoutMs
	}
	fwd := rawArgs(args)
	fwd["timeoutMs"] = timeout
	// The extension returns on its own at timeoutMs; leave room for the last
	// poll and the round-trip so the bridge never times out first.
	raw, err := send("wait_for", fwd, timeout+15000)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}
