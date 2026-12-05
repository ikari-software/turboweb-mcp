package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// expectUrl guard (turboweb-ai5.12).
//
// Agents used to open execute_js snippets with hand-written identity checks
// such as `if (location.host !== 'www.cpcwiki.eu') return 'WRONG'`, because a
// tab can navigate away (a redirect, a login wall, the human clicking) between
// two tool calls. Every tab-scoped tool now takes an optional expectUrl regex:
// when the tab's current URL does not match, the call is refused before it
// reaches the page, and the refusal names the URL the tab is actually on.

const expectURLParamName = "expectUrl"

const expectURLDescription = "Optional guard: a regular expression (Go RE2 syntax, e.g. " +
	"\"^https://www\\\\.pcbway\\\\.com/orderonline\") the tab's current URL must match. " +
	"If it does not, the call is refused without touching the page and the error " +
	"names the URL the tab is on. Use it when the tab may have navigated since you last looked."

// tabURLLookup returns the current URL of the tab an argument names. A var so
// tests can stand in for the browser.
var tabURLLookup = func(tabID any) (string, error) {
	// rawArgs stamps the caller's identity, so the browser's approval gate
	// applies to this read as to any other. No intent: the guarded call's own
	// narration is the one the human should see.
	raw, err := send("tab_url", rawArgs(map[string]any{"tabId": tabID}), 5000)
	if err != nil {
		return "", err
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("reading the tab's URL: %v", err)
	}
	return out.URL, nil
}

// expectURLParam declares the expectUrl argument; addTool adds it to every
// tool that takes a tabId.
func expectURLParam() mcp.ToolOption {
	return mcp.WithString(expectURLParamName, mcp.Description(expectURLDescription))
}

// requireExpectedURL wraps a tab-scoped tool so that, when expectUrl is given,
// the call runs only if the tab's current URL matches it.
func requireExpectedURL(name string, h server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.GetArguments()
		pattern, _ := args[expectURLParamName].(string)
		if pattern == "" {
			return h(ctx, req)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf(
				"%s: expectUrl %q is not a valid regular expression (Go RE2 syntax: no lookarounds or backreferences): %v",
				name, pattern, err)), nil
		}
		url, err := tabURLLookup(args["tabId"])
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("%s: could not check expectUrl: %v", name, err)), nil
		}
		if !re.MatchString(url) {
			return mcp.NewToolResultError(fmt.Sprintf(
				"Refused %s: tab %v is on %s, which does not match expectUrl %q. Nothing was done. "+
					"Navigate the tab back, pick the right tab from list_tabs, or adjust expectUrl.",
				name, args["tabId"], url, pattern)), nil
		}
		return h(ctx, req)
	}
}
