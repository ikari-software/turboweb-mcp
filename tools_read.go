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
}

func handleReadForm(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	raw, err := send("read_form", rawArgs(req.GetArguments()))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(raw)), nil
}
