package main

import "github.com/mark3labs/mcp-go/mcp"

// Shared element targeting (turboweb-ai5.1).
//
// click, fill_input, type_text and query_elements resolve their element
// through one resolver in the content script (resolveElement / findTargets in
// extension/content.js). These options declare its parameters. Everything is
// data: a CSS selector, a substring and a regex source. The extension compiles
// the regex with the RegExp constructor; nothing the server sends is run as
// code, which is what lets these tools replace execute_js on browsers that
// have no code execution (the AMO Firefox build).

// targetingConfig names the text parameters (type_text already uses `text`
// for what to type) and says what visibleOnly defaults to for the tool.
type targetingConfig struct {
	textParam, regexParam string
	visibleDefault        bool
}

var (
	elementTargeting = targetingConfig{"text", "textRegex", true}
	typeTargeting    = targetingConfig{"targetText", "targetTextRegex", true}
	queryTargeting   = targetingConfig{"text", "textRegex", false}
)

// targetingOpts declares text/textRegex, visibleOnly, nth and within.
func targetingOpts(c targetingConfig) []mcp.ToolOption {
	vis := "Only consider visible elements (default true). Pass false to reach hidden ones."
	if !c.visibleDefault {
		vis = "Only return visible elements (default false: hidden matches are listed too)."
	}
	return []mcp.ToolOption{
		mcp.WithString(c.textParam, mcp.Description(
			"Match by the element's text: a case-insensitive substring of its visible text, "+
				"with whitespace collapsed. Form fields match by their label, aria-label, placeholder "+
				"or title instead. Combine with selector to narrow (e.g. selector \"button\" + "+
				c.textParam+" \"Add to cart\"). Without a selector the innermost element containing "+
				"the text is used.")),
		mcp.WithString(c.regexParam, mcp.Description(
			"Like "+c.textParam+" but a regular expression (JavaScript syntax), either a bare "+
				"source (\"^Buy\\\\b\") or a /source/flags literal (\"/pinout|FG484/i\").")),
		mcp.WithBoolean("visibleOnly", mcp.Description(vis)),
		mcp.WithNumber("nth", mcp.Description(
			"0-based index among the matching elements, in document order (default 0).")),
		mcp.WithObject("within",
			mcp.Description(
				"Limit the search to the nearest container matching within.selector whose text "+
					"matches within.text / within.textRegex. Example: the quantity input in the "+
					"table row that mentions a part number is "+
					"{selector:\"input\", within:{selector:\"tr\", text:\"200-SSQ12501SD\"}}."),
			mcp.Properties(map[string]any{
				"selector":  map[string]any{"type": "string", "description": "CSS selector for the container, e.g. \"tr\", \"li\", \".card\""},
				"text":      map[string]any{"type": "string", "description": "Case-insensitive substring the container's text must contain"},
				"textRegex": map[string]any{"type": "string", "description": "Regular expression the container's text must match"},
			}),
		),
	}
}

// withTargeting adds the targeting options to an already-built tool, so the
// tool's own declaration stays as it was.
func withTargeting(c targetingConfig, tool mcp.Tool) mcp.Tool {
	for _, opt := range targetingOpts(c) {
		opt(&tool)
	}
	return tool
}
