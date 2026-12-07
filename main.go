package main

import (
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

var logger = log.New(os.Stderr, "[turboweb] ", 0)

// serverVersion is advertised to MCP clients and to /version on the
// daemon. Bumping it on a release lets running MCP instances detect a
// stale daemon and respawn it instead of routing through the old build.
// The single source of truth is the repo-root VERSION file, injected at
// build time via -ldflags "-X main.serverVersion=$(VERSION)". The "dev"
// fallback keeps `go run .`, tests, and IDE debuggers working without make.
var serverVersion = "dev"

func main() {
	// --ws-server: run as a standalone WebSocket daemon (no MCP stdio).
	if len(os.Args) > 1 && os.Args[1] == "--ws-server" {
		logger.Println("Starting as WebSocket daemon")
		initDaemonInfo()
		if err := RunDaemon(); err != nil {
			fmt.Fprintf(os.Stderr, "Daemon error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// --self-update: download + install the latest release, then exit.
	// Lets a SessionStart hook (or a manual run) upgrade the binary
	// without going through the self_update MCP tool.
	if len(os.Args) > 1 && os.Args[1] == "--self-update" {
		res, err := performSelfUpdate()
		if err != nil {
			fmt.Fprintf(os.Stderr, "self-update failed: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(res.Message)
		return
	}

	initSession()
	initHaiku()
	initGemini()
	loadBrowserConfig()
	if err := initDB(); err != nil {
		logger.Printf("Warning: custom tools DB failed to init: %v", err)
	}

	go startWebSocket()

	hooks := &server.Hooks{}
	hooks.AddAfterInitialize(initializeHook())

	s := server.NewMCPServer(
		"turboweb",
		serverVersion,
		// listChanged: the code tools come and go with the browsers that
		// can run them (see codeexec.go).
		server.WithToolCapabilities(true),
		server.WithToolFilter(codeToolFilter),
		server.WithHooks(hooks),
		// Surface a top-level instruction the host can fold into the
		// system prompt. Every tool call should be preceded by an
		// `intent` argument — a one-line natural-language narration of
		// what the agent is about to do. The browser popup and on-page
		// overlay rely on this so the human user can follow along
		// without having to expand each tool-call dump.
		server.WithInstructions(strings.TrimSpace(`
TurboWeb MCP drives a real browser tab on the user's screen — a human is
watching. ⚠️ Every tool call MUST include `+"`intent`"+`: one short sentence
narrating what you're about to do (shown live as a toast on the page and in
the extension popup). Without it the overlay goes silent.

⚠️ Prefer user-visible tools — `+"`click` / `type_text` / `scroll`"+` (or
`+"`cdp_*`"+` when you need trusted events) — over `+"`execute_js`"+`, which
bypasses the overlay entirely. For reads, prefer `+"`extract_text` / `find_text`"+`
/ `+"`inspect` / `get_interactive_map`"+` — they animate; raw JS reads don't.

⚠️ Call `+"`introduce`"+` FIRST, once per session: your plain name, your exact
model ID only if you are told it (never a guess), and as `+"`task`"+` the whole job
the user gave you, not your next step. The human's approval can last days.
Every other tool refuses to run until you do. If they haven't answered the
approval window yet, introduce says so: carry on and check back later.

⚠️ Every tab-scoped tool needs a `+"`tabId`"+`: take one from `+"`list_tabs`"+`, or call
`+"`open_tab`"+` for a tab of your own. There is no implicit "active tab".

For deeper guidance, invoke the `+"`agent-rules`"+` prompt.
`)),
	)
	mcpServer = s

	registerAllTools(s)
	registerPrompts(s)

	logger.Printf("turboweb MCP server running (stdio) — session: %s", getSessionLabel())
	if err := server.ServeStdio(s); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
}

func registerAllTools(s *server.MCPServer) {
	registerSessionTools(s)
	registerBrowserTools(s)
	registerTabTools(s)
	registerDomTools(s)
	registerFrameTools(s)
	registerFormTools(s)
	registerReadTools(s)
	registerInteractionTools(s)
	registerJsTools(s)
	registerDebugTools(s)
	registerFileTools(s)
	registerFetchTools(s)
	registerWaitTools(s)
	registerDialogTools(s)
	registerUpdateTools(s)
	registerCustomTools(s)
}

// textResult converts any value to a JSON text tool result.
func textResult(data any) (*mcp.CallToolResult, error) {
	return mcp.NewToolResultText(toJSON(data)), nil
}

// intentParamDescription is shown to the agent. We keep it a single sentence
// so it fits in the model's tool-list view without dominating each tool's own
// description. The instruction is uniform across every tool.
const intentParamDescription = "Required: a one-sentence narration of what you're about to do (and ideally why), written for the human watching. Shown live in the browser popup and on the page itself, so the user can follow along without reading every tool call. Example: \"Clicking Submit because the form is filled.\""

// addTool wraps server.AddTool, injecting a uniform `intent` parameter into
// every tool's input schema. The agent fills it in to narrate each call; the
// MCP server pulls it out (see rawArgs) and forwards it as `_intent` to the
// extension and on-page overlay rather than to the tool handler itself.
//
// `intent` is marked Required so MCP hosts that validate input (Claude Code,
// Cursor, etc.) reject calls without one — forcing the agent to write a
// one-line narration before the tool executes. This is what makes the
// "calling turboweb 2 times" transcript line in Claude Code expand to
// readable per-call descriptions.
func addTool(s *server.MCPServer, tool mcp.Tool, handler server.ToolHandlerFunc) {
	if tool.InputSchema.Properties == nil {
		tool.InputSchema.Properties = map[string]any{}
	}
	if _, exists := tool.InputSchema.Properties["intent"]; !exists {
		tool.InputSchema.Properties["intent"] = map[string]any{
			"type":        "string",
			"description": intentParamDescription,
		}
	}
	if !slices.Contains(tool.InputSchema.Required, "intent") {
		tool.InputSchema.Required = append(tool.InputSchema.Required, "intent")
	}
	// Tools that declare a `frame` param honor the sticky default frame
	// (frame_set); non-frame tools are untouched. One chokepoint covers every
	// frame-aware tool — DOM and cdp_* alike — with no per-tool wiring.
	// `navigate` is excluded: there `frame` means "navigate THIS frame", a
	// deliberate per-call target, so silently inheriting a sticky frame would
	// turn a full-page navigation into a frame-only one.
	if _, hasFrame := tool.InputSchema.Properties["frame"]; hasFrame && tool.Name != "navigate" {
		handler = injectStickyFrame(handler)
	}
	// Tools that declare a `tabId` must be given one: with several agents and
	// a human sharing the browser, "whichever tab is focused" is not a target.
	if _, hasTab := tool.InputSchema.Properties["tabId"]; hasTab {
		if !slices.Contains(tool.InputSchema.Required, "tabId") {
			tool.InputSchema.Required = append(tool.InputSchema.Required, "tabId")
		}
		// expectUrl guard: inside requireTabID, so it only runs with a valid tabId.
		if _, exists := tool.InputSchema.Properties[expectURLParamName]; !exists {
			expectURLParam()(&tool)
		}
		handler = requireExpectedURL(tool.Name, handler)
		handler = requireTabID(tool.Name, handler)
	}
	// Catch jQuery/Playwright text pseudo-classes in selectors before the
	// browser rejects them with a bare SyntaxError.
	_, hasSel := tool.InputSchema.Properties["selector"]
	_, hasFrame := tool.InputSchema.Properties["frame"]
	_, hasWithin := tool.InputSchema.Properties["within"]
	if hasSel || hasFrame || hasWithin {
		handler = rejectTextPseudo(handler)
	}
	handler = withErrorHints(handler)
	handler = requireIntroduction(tool.Name, handler)
	s.AddTool(tool, handler)
}
