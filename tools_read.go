package main

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// Structured read tools that replace common execute_js snippets (bd epic
// turboweb-ai5). Each is fixed logic in the extension's content script and
// takes data parameters only: nothing the server sends is evaluated as code,
// so they work in builds without code execution (the AMO Firefox build).
func registerReadTools(s *server.MCPServer) {
	// --- read_form ---
	addTool(s,
		mcp.NewTool("read_form",
			mcp.WithDescription("Read a form's complete state in one call: every field's name, id, type, "+
				"live value, checked state, label, visibility, required/disabled flags, and select options "+
				"with their text; radio and checkbox groups with each choice's label and which are picked "+
				"(groups[]); validation state per field (invalid, validationMessage) plus visible error "+
				"messages (errors[]); and with serialize:true the name=value pairs exactly as the form "+
				"would submit them (like jQuery .serialize()). Targets the form or container at `selector`, "+
				"or else the page's largest <form>. Password values are never returned."),
			tabIDParam(),
			mcp.WithString("selector", mcp.Description("CSS selector of the <form> or of any container holding the fields (default: the largest <form>, else the whole page)")),
			mcp.WithBoolean("visibleOnly", mcp.Description("Only return fields the user can see (default false). Styled radios/checkboxes count as visible when their label is")),
			mcp.WithBoolean("includeHidden", mcp.Description("Include <input type=hidden> fields in fields[] (default false; serialize always includes them)")),
			mcp.WithBoolean("serialize", mcp.Description("Also return pairs[[name, value]] and serialized (urlencoded) as the form would submit them (default false)")),
			mcp.WithBoolean("includeOptions", mcp.Description("Include select options and radio/checkbox groups (default true)")),
			mcp.WithBoolean("errors", mcp.Description("Include validation state and visible error messages (default true)")),
			frameOpt(),
		),
		handleReadForm,
	)

	// --- extract_table ---
	addTool(s,
		mcp.NewTool("extract_table",
			mcp.WithDescription("Read a table as rows keyed by column header: rows[{index, cells:{header: text}, "+
				"selector, links?}]. Works on <table> and ARIA tables/grids. Picks the table at `selector`, "+
				"or the first table with a header containing `hasHeader`, or else the table with the most rows. "+
				"Filter rows with rowText (substring) or rowRegex, keep only some `columns`, page with "+
				"limit/offset (nextOffset when more rows match). Header names are made unique (\"Price (2)\"); "+
				"a table without a header row gets col1, col2, …"),
			tabIDParam(),
			mcp.WithString("selector", mcp.Description("CSS selector of the table, or of a container to search for tables in")),
			mcp.WithString("hasHeader", mcp.Description("Pick the first table with a column header containing this text (case-insensitive)")),
			mcp.WithString("rowText", mcp.Description("Only rows whose text contains this (case-insensitive unless caseSensitive)")),
			mcp.WithString("rowRegex", mcp.Description("Only rows whose text matches this JavaScript regular expression (cells joined with \" | \")")),
			mcp.WithBoolean("caseSensitive", mcp.Description("Case-sensitive rowText/rowRegex matching (default false)")),
			mcp.WithArray("columns",
				mcp.Description("Only return these columns, by header name (exact, then case-insensitive). Unknown names are listed in missingColumns"),
				mcp.Items(map[string]any{"type": "string"}),
			),
			mcp.WithBoolean("includeLinks", mcp.Description("Include each row's links as links[{text, href}] (default false)")),
			mcp.WithNumber("limit", mcp.Description("Max rows to return (default 100, max 1000)")),
			mcp.WithNumber("offset", mcp.Description("Skip this many matching rows (paging; use nextOffset)")),
			frameOpt(),
		),
		handleExtractTable,
	)
}

func handleReadForm(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	raw, err := send("read_form", rawArgs(req.GetArguments()))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}

func handleExtractTable(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	raw, err := send("extract_table", rawArgs(req.GetArguments()))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}
