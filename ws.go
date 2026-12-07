package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const wsPort = 18321

// jsBrowserFingerprint is evaluated via execute_js on each connected tab to
// identify the browser brand.  Zen Browser is a Firefox fork whose
// navigator.userAgent is a stock Firefox string — "Zen" never appears in it —
// so we probe window.zen (a global Zen exposes in content contexts) and prefix
// "Zen/" onto the UA when found, giving the switch below a token to match on.
const jsBrowserFingerprint = `(function(){` +
	`var ua=navigator.userAgent;` +
	`try{if(typeof window.zen!=='undefined')return 'Zen/'+ua;}catch(e){}` +
	`return ua;` +
	`})()`

// BrowserConnection represents a connected Chrome/Arc/Brave/Edge extension.
type BrowserConnection struct {
	conn     *websocket.Conn
	name     string
	instance string // per-profile ID from the extension's hello; keys tab refs
	// extVersion / installType come from the extension's hello ("" from
	// extensions older than 1.18). installType is chrome.management's:
	// "normal" (store or .xpi install), "development" (unpacked/temporary)...
	extVersion  string
	installType string
	// namedByHello: the extension named its browser itself. The page
	// fingerprint refresh in sendListTabs must not override it: in a
	// Zen page window.zen is absent, so the page reports stock Firefox.
	namedByHello bool
	// caps is what the extension build says it can do (capEval, see
	// codeexec.go). capsKnown is false for extensions older than caps.
	caps      []string
	capsKnown bool
	seq       int          // connection number, the tab-ref key for extensions without an instance ID
	tabIDs    map[int]bool // tabID -> isActive (true when that tab is the focused one)
	mu        sync.Mutex   // protects conn writes
}

type pendingRequest struct {
	resultCh chan json.RawMessage
	errCh    chan error
	timer    *time.Timer
}

var (
	browsers   = make(map[*websocket.Conn]*BrowserConnection)
	browsersMu sync.RWMutex

	pending   = make(map[string]*pendingRequest)
	pendingMu sync.Mutex

	nextID atomic.Int64

	connSeq atomic.Int64

	upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			// Allow connections with no Origin header (e.g. Chrome extensions, CLI tools)
			if origin == "" {
				return true
			}
			// Allow localhost origins only
			for _, allowed := range []string{
				"http://127.0.0.1", "http://localhost",
				"https://127.0.0.1", "https://localhost",
				"chrome-extension://",
				"moz-extension://",
			} {
				if len(origin) >= len(allowed) && origin[:len(allowed)] == allowed {
					return true
				}
			}
			logger.Printf("WebSocket connection rejected: origin %q not allowed", origin)
			return false
		},
	}

	// Relay client state (used by MCP instances connecting to the daemon).
	relayConn *websocket.Conn
	relayMu   sync.Mutex // protects relayConn writes
	useRelay  bool       // set once at startup, not changed after

	// relayClients tracks connected MCP relay clients (daemon only).
	// Each entry carries the client's self-reported label/sessionType so the
	// daemon can attribute commands to a specific agent and surface them in
	// the extension popup.
	relayClients   = make(map[*websocket.Conn]*relayClientInfo)
	relayClientsMu sync.Mutex
)

// relayClientInfo tracks metadata for a connected MCP relay client. We
// only keep what the popup actually renders: label (display), sessionType
// (chip), pid (debug hint), connection time, and the daemon-assigned hue
// used to colour-code the agent on the popup, cursor, and toast when
// multiple agents drive the same browser.
type relayClientInfo struct {
	conn        *websocket.Conn
	label       string
	sessionType string
	displayName string
	// profile holds the rest of the agent's self-description (hostName,
	// agentName, model, task, project, clientName, clientVersion). Only
	// whitelisted string fields are kept; see relayProfileFields.
	profile     map[string]string
	pid         int
	connectedAt time.Time
	// id names this agent session to the browser, which asks its user to
	// approve it. Derived from a key the client mints once per process, so
	// an approval survives the client reconnecting.
	id string
	// remote and origin are where the connection came from, as seen by
	// the daemon (not self-reported): the peer address and Origin header.
	remote string
	origin string
	// hue is a 0–359 degree value assigned by computeClientHues based on
	// the agent's position in the connectedAt-sorted list. First agent
	// gets the brand orange hue (40°); each subsequent agent steps by
	// hueStep° (45°) and wraps modulo 360. Stable as long as the agent
	// doesn't reconnect — see computeClientHues for the assignment rule.
	hue int
	// writeMu serialises writes to conn: replies from the read loop and
	// pushes from elsewhere (notifyBrowsersChanged) share it.
	writeMu *sync.Mutex
}

// brandHue is the canonical orange hue of the project's mark (#d29922
// ≈ HSL(40°, 78%, 48%)). hueStep is the amount we rotate between
// consecutive agents — small enough that the family still feels orange-
// adjacent for the first few agents, large enough that two adjacent
// agents are visually distinguishable.
const (
	brandHue = 40
	hueStep  = 45
)

// computeClientHues assigns each relay client a stable hue based on its
// position in the connectedAt-sorted list. Idempotent; safe to call
// every time the client set changes. Must be called with relayClientsMu
// held by the caller.
func computeClientHues() {
	type entry struct {
		info *relayClientInfo
		at   time.Time
	}
	entries := make([]entry, 0, len(relayClients))
	for _, c := range relayClients {
		entries = append(entries, entry{info: c, at: c.connectedAt})
	}
	// Sort oldest first so the first connected agent keeps the brand
	// hue and newcomers rotate.
	sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	for i, e := range entries {
		e.info.hue = ((brandHue+i*hueStep)%360 + 360) % 360
	}
}

// --- Daemon mode: runs the WS server as a standalone singleton ---

// RunDaemon starts the WebSocket server in daemon mode.
// It serves browser extension connections on / (WS), MCP relay
// connections on /relay (WS), and a /version probe (HTTP JSON) used by
// MCP instances to detect a stale daemon after a rebuild.
func RunDaemon() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", handleVersion)
	mux.HandleFunc("/extensions", handleExtensions)
	mux.HandleFunc("/reload-extension", handleReloadExtension)
	mux.HandleFunc("/", handleWSConnection)
	mux.HandleFunc("/relay", handleRelayConnection)

	addr := fmt.Sprintf("127.0.0.1:%d", wsPort)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %d already in use (daemon already running?): %w", wsPort, err)
	}

	logger.Printf("Daemon WebSocket server on ws://%s", addr)
	// Warm the release-check cache in the background so connection_status
	// can surface "update available" without a blocking GitHub call.
	startUpdateChecker()
	return http.Serve(ln, mux)
}

// handleRelayConnection handles a MCP instance connecting as a relay client.
func handleRelayConnection(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Printf("Relay upgrade error: %v", err)
		return
	}

	// Use a mutex for this specific conn's writes since multiple goroutines respond.
	writeMu := &sync.Mutex{}
	info := &relayClientInfo{
		conn: conn, connectedAt: time.Now(),
		id: randomHex(8), remote: r.RemoteAddr, origin: r.Header.Get("Origin"),
		writeMu: writeMu,
	}
	relayClientsMu.Lock()
	relayClients[conn] = info
	count := len(relayClients)
	relayClientsMu.Unlock()
	logger.Printf("MCP relay client connected (%d client(s))", count)
	broadcastClientsToBrowsers()

	defer func() {
		relayClientsMu.Lock()
		delete(relayClients, conn)
		remaining := len(relayClients)
		relayClientsMu.Unlock()
		conn.Close()
		logger.Printf("MCP relay client disconnected (%d client(s) remaining)", remaining)
		broadcastClientsToBrowsers()
	}()

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			break
		}

		// Try control message first (register).
		var ctrl struct {
			Type        string `json:"type"`
			Label       string `json:"label"`
			SessionType string `json:"sessionType"`
			DisplayName string `json:"displayName"`
			PID         int    `json:"pid"`
		}
		if json.Unmarshal(message, &ctrl) == nil && ctrl.Type == "register" {
			var raw map[string]any
			_ = json.Unmarshal(message, &raw)
			relayClientsMu.Lock()
			info.label = ctrl.Label
			info.sessionType = ctrl.SessionType
			info.displayName = ctrl.DisplayName
			info.profile = pickRelayProfile(raw)
			info.pid = ctrl.PID
			if key, _ := raw["key"].(string); key != "" {
				info.id = clientIDFromKey(key)
			}
			// Compute hue inline so the very first command after
			// register can be tagged correctly — the debounced
			// broadcastClientsToBrowsers below would otherwise leave
			// a 100ms window where commands have no hue assignment.
			computeClientHues()
			relayClientsMu.Unlock()
			logger.Printf("Relay client registered: label=%s type=%s pid=%d hue=%d", ctrl.Label, ctrl.SessionType, ctrl.PID, info.hue)
			broadcastClientsToBrowsers()
			continue
		}

		var req struct {
			ID      string         `json:"id"`
			Action  string         `json:"action"`
			Params  map[string]any `json:"params,omitempty"`
			Timeout int            `json:"timeout"`
		}
		if json.Unmarshal(message, &req) != nil || req.ID == "" {
			continue
		}

		// Attach client metadata so the extension can attribute the command.
		if req.Params == nil {
			req.Params = map[string]any{}
		}
		// Drop anything the client tried to reserve for the server before
		// stamping our own. An agent reaches this with a `_internal: true`
		// that would skip the browser's approval gate, or a `_client` that
		// would write its own consent prompt. rawArgs already strips these
		// from tool arguments; this covers a relay client that speaks the
		// protocol directly and never goes through the tool layer.
		for k := range req.Params {
			if reservedParam(k) {
				delete(req.Params, k)
			}
		}
		relayClientsMu.Lock()
		if info.label != "" {
			req.Params["_clientLabel"] = info.label
		}
		if info.sessionType != "" {
			req.Params["_clientType"] = info.sessionType
		}
		if info.displayName != "" {
			req.Params["_clientName"] = info.displayName
		}
		// _clientHue lets the extension tint the cursor + toast +
		// activity-row per agent so a human watching can distinguish
		// who's driving when multiple agents share a tab.
		req.Params["_clientHue"] = info.hue
		// Set unconditionally: the browser decides whether to obey a
		// command by this, so a client must not be able to supply its own.
		req.Params["_client"] = info.stamp()
		relayClientsMu.Unlock()

		go func(reqID, action string, params map[string]any, timeout int) {
			result, err := sendDirect(action, params, timeout)
			var resp []byte
			if err != nil {
				resp, _ = json.Marshal(map[string]any{"id": reqID, "error": err.Error()})
			} else {
				resp, _ = json.Marshal(map[string]any{"id": reqID, "result": result})
			}
			writeMu.Lock()
			conn.WriteMessage(websocket.TextMessage, resp)
			writeMu.Unlock()
		}(req.ID, req.Action, req.Params, req.Timeout)
	}
}

// broadcastExtensionReload sends a reload_extension message to every connected
// browser. The extension's background service worker calls chrome.runtime.reload()
// on receipt, picking up freshly extracted files from the extension directory.
func broadcastExtensionReload(version string) {
	msg, _ := json.Marshal(map[string]string{"type": "reload_extension", "version": version})
	browsersMu.RLock()
	conns := make([]*BrowserConnection, 0, len(browsers))
	for _, bc := range browsers {
		conns = append(conns, bc)
	}
	browsersMu.RUnlock()
	for _, bc := range conns {
		bc.mu.Lock()
		_ = bc.conn.WriteMessage(websocket.TextMessage, msg)
		bc.mu.Unlock()
	}
}

// broadcastDebounce coalesces a burst of broadcastClientsToBrowsers() calls
// into a single push. Fan-out across N relay clients × M browsers can storm
// when editors flap (CI spawning short-lived MCP processes, the user opening
// multiple project tabs at once); without debouncing we'd write the entire
// client list to every browser per event. 100ms is well under human
// perception and well over the duration of typical register/disconnect
// bursts.
var (
	broadcastTimerMu sync.Mutex
	broadcastTimer   *time.Timer
)

const broadcastDebounceWindow = 100 * time.Millisecond

// broadcastClientsToBrowsers schedules a push of the current MCP client set
// to every connected browser extension, debounced so a burst of calls
// collapses into one. The extension surfaces this in the popup so the user
// can see which agents are talking to them. Safe to call from any goroutine.
func broadcastClientsToBrowsers() {
	broadcastTimerMu.Lock()
	defer broadcastTimerMu.Unlock()
	if broadcastTimer != nil {
		broadcastTimer.Stop()
	}
	broadcastTimer = time.AfterFunc(broadcastDebounceWindow, doBroadcastClientsToBrowsers)
}

// doBroadcastClientsToBrowsers actually serialises the client list and
// pushes it to every browser. Called via broadcastTimer; never called
// directly from outside.
func doBroadcastClientsToBrowsers() {
	clients := []map[string]any{}

	relayClientsMu.Lock()
	// Recompute hues on every broadcast so the assignment is always
	// consistent with the current set (no orphaned hues, no gaps).
	computeClientHues()
	for _, c := range relayClients {
		label := c.label
		if label == "" {
			label = fmt.Sprintf("anon#%p", c.conn)
		}
		entry := map[string]any{
			"label":       label,
			"sessionType": c.sessionType,
			"connectedAt": c.connectedAt.UnixMilli(),
			"hue":         c.hue,
			"id":          c.id,
			"remote":      c.remote,
		}
		if c.origin != "" {
			entry["origin"] = c.origin
		}
		if c.displayName != "" {
			entry["displayName"] = c.displayName
		}
		for k, v := range c.profile {
			entry[k] = v
		}
		if c.pid != 0 {
			entry["pid"] = c.pid
		}
		clients = append(clients, entry)
	}
	relayClientsMu.Unlock()

	// In-process MCP mode: this process is itself the only client. The
	// MCP-side calls broadcastClientsToBrowsers() too, so include our own
	// session metadata for browsers.
	if len(clients) == 0 && getSessionLabel() != "" {
		clients = append(clients, snapshotSession())
	}

	msg, _ := json.Marshal(map[string]any{"type": "mcp_clients", "clients": clients, "serverVersion": serverVersion})

	browsersMu.RLock()
	conns := make([]*BrowserConnection, 0, len(browsers))
	for _, bc := range browsers {
		conns = append(conns, bc)
	}
	browsersMu.RUnlock()

	for _, bc := range conns {
		bc.mu.Lock()
		_ = bc.conn.WriteMessage(websocket.TextMessage, msg)
		bc.mu.Unlock()
	}
}

// --- MCP instance mode: connect to daemon as relay client ---

// startWebSocket connects to the daemon as a relay client.
// If the daemon isn't running, it spawns one first.
func startWebSocket() {
	if err := ensureDaemon(); err != nil {
		logger.Printf("Failed to ensure daemon: %v", err)
		// Fall back to running WS server in-process (legacy single-instance mode).
		startInProcess()
		return
	}

	useRelay = true
	go connectRelay()
}

// startInProcess runs the WS server in-process (fallback for when daemon can't start).
func startInProcess() {
	mux := http.NewServeMux()
	mux.HandleFunc("/reload-extension", handleReloadExtension)
	mux.HandleFunc("/", handleWSConnection)
	addr := fmt.Sprintf("127.0.0.1:%d", wsPort)
	logger.Printf("WebSocket server on ws://%s (in-process)", addr)
	if err := http.ListenAndServe(addr, mux); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Printf("WebSocket server error: %v", err)
	}
}

// connectRelay connects to the daemon's /relay endpoint with reconnection.
func connectRelay() {
	url := fmt.Sprintf("ws://127.0.0.1:%d/relay", wsPort)
	backoff := 200 * time.Millisecond
	maxBackoff := 5 * time.Second

	for {
		conn, _, err := websocket.DefaultDialer.Dial(url, nil)
		if err != nil {
			// Daemon may have died — try restarting it.
			if restartErr := ensureDaemon(); restartErr != nil {
				logger.Printf("Relay connect failed, daemon restart failed: %v", restartErr)
			}
			logger.Printf("Relay connect failed: %v (retry in %v)", err, backoff)
			time.Sleep(backoff)
			if backoff < maxBackoff {
				backoff = backoff * 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			continue
		}

		backoff = 200 * time.Millisecond
		relayMu.Lock()
		relayConn = conn
		relayMu.Unlock()
		logger.Printf("Connected to daemon as relay client")

		// Identify ourselves to the daemon so it can attribute our commands.
		relayMu.Lock()
		_ = conn.WriteMessage(websocket.TextMessage, registerMessage())
		relayMu.Unlock()

		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				logger.Printf("Relay connection lost: %v", err)
				break
			}
			var msg struct {
				ID     string          `json:"id"`
				Type   string          `json:"type,omitempty"`
				Result json.RawMessage `json:"result,omitempty"`
				Error  string          `json:"error,omitempty"`
			}
			if json.Unmarshal(message, &msg) != nil {
				continue
			}
			if msg.ID == "" {
				// The daemon's push when browsers connect, introduce
				// themselves or leave: the code tools may need hiding.
				if msg.Type == "browsers_changed" {
					go browsersChanged()
				}
				continue
			}

			pendingMu.Lock()
			p, ok := pending[msg.ID]
			if ok {
				delete(pending, msg.ID)
			}
			pendingMu.Unlock()

			if ok {
				p.timer.Stop()
				if msg.Error != "" {
					p.errCh <- errors.New(msg.Error)
				} else {
					p.resultCh <- msg.Result
				}
			}
		}

		relayMu.Lock()
		relayConn = nil
		relayMu.Unlock()
		conn.Close()

		// Fail every in-flight relay request immediately so callers
		// don't hang for the 30s tool timeout while we're reconnecting.
		// Without this, every Claude tool call mid-daemon-restart looks
		// stuck for 30s and the agent assumes "MCP isn't seeing a
		// connection" — even though the next call would succeed.
		failAllPending("relay connection to daemon lost — reconnecting")

		time.Sleep(backoff)
	}
}

// failAllPending wakes every pending request with an error. Used when
// the relay socket dies so callers see the actual failure mode instead
// of waiting out their per-request timeout.
func failAllPending(reason string) {
	pendingMu.Lock()
	for id, p := range pending {
		p.timer.Stop()
		select {
		case p.errCh <- errors.New(reason):
		default:
		}
		delete(pending, id)
	}
	pendingMu.Unlock()
}

// --- Browser connection handling (daemon only) ---

func handleWSConnection(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Printf("WebSocket upgrade error: %v", err)
		return
	}

	bc := &BrowserConnection{
		conn:   conn,
		name:   fmt.Sprintf("browser-%d", len(browsers)+1),
		seq:    int(connSeq.Add(1)),
		tabIDs: make(map[int]bool),
	}
	// Browser name is set by the 'hello' push message the extension sends
	// in ws.onopen — no execute_js round-trip needed. The hello message
	// arrives immediately and requires no active tab.

	browsersMu.Lock()
	browsers[conn] = bc
	count := len(browsers)
	browsersMu.Unlock()
	logger.Printf("Extension connected (%d browser(s) total)", count)
	// Push the current MCP client list right away so the popup is populated
	// without waiting for a registration to happen.
	go broadcastClientsToBrowsers()

	defer func() {
		browsersMu.Lock()
		delete(browsers, conn)
		remaining := len(browsers)
		browsersMu.Unlock()
		forgetDialogs(bc)
		conn.Close()
		logger.Printf("Extension disconnected (%d browser(s) remaining)", remaining)
		notifyBrowsersChanged()
	}()

	// Per-connection write mutex — pong replies race with command writes.
	var writeMu sync.Mutex

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			break
		}

		// Extension identifying itself on connect (sent from ws.onopen).
		// Using a push message avoids the execute_js round-trip that needed
		// an active tab — which could fail with "No active tab found" when
		// the daemon restarts in the background.
		var hello struct {
			Type        string    `json:"type"`
			UA          string    `json:"ua"`
			Instance    string    `json:"instance"`
			Version     string    `json:"version"`
			InstallType string    `json:"installType"`
			Caps        *[]string `json:"caps"`
		}
		if json.Unmarshal(message, &hello) == nil && hello.Type == "hello" && hello.UA != "" {
			bc.mu.Lock()
			bc.instance = hello.Instance
			bc.extVersion = hello.Version
			bc.installType = hello.InstallType
			bc.namedByHello = true
			if hello.Caps != nil {
				bc.caps, bc.capsKnown = *hello.Caps, true
			}
			switch {
			case contains(hello.UA, "Zen"):
				bc.name = "Zen"
			case contains(hello.UA, "Arc"):
				bc.name = "Arc"
			case contains(hello.UA, "Brave"):
				bc.name = "Brave"
			case contains(hello.UA, "Edg"):
				bc.name = "Edge"
			case contains(hello.UA, "Firefox"):
				bc.name = "Firefox"
			case contains(hello.UA, "Chrome"):
				bc.name = "Chrome"
			}
			bc.mu.Unlock()
			notifyBrowsersChanged()
			continue
		}

		// Active health check from the extension service worker. We
		// reply synchronously so the SW can compare round-trip time
		// and tear down a zombie WS that Chrome killed silently.
		var ping struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(message, &ping) == nil && ping.Type == "ping" {
			pong, _ := json.Marshal(map[string]any{"type": "pong", "id": ping.ID})
			writeMu.Lock()
			_ = conn.WriteMessage(websocket.TextMessage, pong)
			writeMu.Unlock()
			continue
		}

		// A native dialog opened or closed on one of this browser's tabs
		// (turboweb-ntb); sendTo refuses calls to a blocked tab.
		if bytes.Contains(message, []byte(`"type":"dialog"`)) && handleDialogPush(bc, message) {
			continue
		}

		var msg struct {
			ID     string          `json:"id"`
			Result json.RawMessage `json:"result,omitempty"`
			Error  string          `json:"error,omitempty"`
		}
		if json.Unmarshal(message, &msg) != nil || msg.ID == "" {
			continue
		}

		pendingMu.Lock()
		p, ok := pending[msg.ID]
		if ok {
			delete(pending, msg.ID)
		}
		pendingMu.Unlock()

		if ok {
			p.timer.Stop()
			if msg.Error != "" {
				p.errCh <- errors.New(msg.Error)
			} else {
				p.resultCh <- msg.Result
			}
		}
	}
}

func getOpenBrowsers() []*BrowserConnection {
	browsersMu.RLock()
	defer browsersMu.RUnlock()
	var open []*BrowserConnection
	for _, bc := range browsers {
		open = append(open, bc)
	}
	return open
}

// approvalSummary asks every connected browser where this agent stands, so the
// agent can be told "you are pending/denied/approved" instead of being left to
// infer it from failures. Read-only: the extension never opens a prompt for it.
//
// Each browser answers independently, so two browsers legitimately disagree;
// the caller gets one entry per browser rather than a single collapsed verdict,
// because the agent has to know which window to ask its user to answer.
// Browsers on an extension too old to answer are left out.
func approvalSummary(open []*BrowserConnection, stamp map[string]any) []map[string]any {
	type answer struct {
		at   int
		body map[string]any
		err  error
	}
	answers := make(chan answer, len(open))
	for i, bc := range open {
		// The stamp rides along so the browser can answer about *this* agent.
		p := internalParams("_client", stamp)
		go func(i int, bc *BrowserConnection) {
			raw, err := sendTo(bc, "approval_state", p, 2000)
			if err != nil {
				answers <- answer{at: i, err: err}
				return
			}
			var body map[string]any
			if json.Unmarshal(raw, &body) != nil {
				answers <- answer{at: i, err: fmt.Errorf("unreadable answer from %s", bc.tabPrefix())}
				return
			}
			// Name the browser by the same ref list_tabs returns, so the agent
			// can map an answer onto the browser it has to act in.
			body["browser"] = bc.tabPrefix()
			bc.mu.Lock()
			body["name"] = bc.name
			bc.mu.Unlock()
			answers <- answer{at: i, body: body}
		}(i, bc)
	}
	out := make([]map[string]any, 0, len(open))
	for range open {
		a := <-answers
		if a.err != nil {
			continue // an extension from before this feature cannot answer
		}
		out = append(out, a.body)
	}
	return out
}

// extensionInfo describes one connected browser's extension in
// connection_status. Version and InstallType are empty for extensions older
// than 1.18, which did not report them. Outdated is set when the version is
// known to be behind the latest release.
type extensionInfo struct {
	Browser     string `json:"browser"`
	Version     string `json:"version,omitempty"`
	InstallType string `json:"installType,omitempty"`
	Outdated    bool   `json:"outdated,omitempty"`
	// CanRunCode: the extension can run execute_js / adapt_script. False
	// for the addons.mozilla.org build (see codeexec.go).
	CanRunCode bool `json:"canRunCode"`
}

// extensionsOf lists the extensions of the given connections.
func extensionsOf(open []*BrowserConnection) []extensionInfo {
	exts := make([]extensionInfo, len(open))
	latest := ""
	if u := peekUpdateStatus(); u != nil {
		latest = u.LatestVersion
	}
	for i, b := range open {
		b.mu.Lock()
		exts[i] = extensionInfo{Browser: b.name, Version: b.extVersion, InstallType: b.installType,
			CanRunCode: !b.capsKnown || slices.Contains(b.caps, capEval)}
		b.mu.Unlock()
		exts[i].Outdated = latest != "" && exts[i].Version != "" && compareVersions(latest, exts[i].Version) > 0
	}
	return exts
}

// handleExtensions serves extensionsOf for the daemon's connections, for the
// --self-update CLI, which has no relay to ask through.
func handleExtensions(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(extensionsOf(getOpenBrowsers()))
}

// connectionStatusJSON returns the daemon's view of connectivity. It must run in
// the process that actually owns the browser WebSockets — the daemon — so
// connection_status routes here through send() rather than reading a relay
// client's (always-empty) browsers map.
//
// caller is the _client stamp of the agent asking. A relay client's stamp is
// attached by the relay handler; without one (in-process mode) it is this
// process's own session.
func connectionStatusJSON(caller map[string]any) json.RawMessage {
	open := getOpenBrowsers()
	names := make([]string, len(open))
	for i, b := range open {
		b.mu.Lock()
		names[i] = b.name
		b.mu.Unlock()
	}
	exts := extensionsOf(open)
	status := map[string]any{
		"connected":      len(open) > 0 || getBiDi() != nil,
		"extension":      len(open) > 0,
		"bidi":           getBiDi() != nil,
		"browsers":       names,
		"extensionCount": len(open),
		"wsPort":         wsPort,
		"version":        serverVersion,
		"extensions":     exts,
	}
	// Surface "an update is available" passively — read-only, from the
	// cache the background checker warms. Never triggers a GitHub call,
	// so connection_status stays within its 3s diagnostic budget.
	if u := peekUpdateStatus(); u != nil && u.UpdateAvailable {
		status["updateAvailable"] = true
		status["latestVersion"] = u.LatestVersion
	}
	// Where this agent stands. Without it a denied agent sees extension:true
	// and every command refused, and has no way to tell that it is the one
	// being turned away. Best-effort: an old extension answers nothing, and a
	// diagnostic must never fail because a browser did not respond.
	if len(open) > 0 {
		// Ask about the agent that called, not this process: in daemon mode
		// localClientStamp is the daemon's own session, which nobody ever
		// approves, so every relay agent would read "needed" forever.
		if caller == nil {
			caller = localClientStamp()
		}
		status["approval"] = approvalSummary(open, caller)
		if approvalSkipped() {
			status["approvalSkipped"] = true
		}
	}
	raw, _ := json.Marshal(status)
	return raw
}

// --- Send functions ---

// sendTo sends a command to a specific browser and waits for the response.
func sendTo(bc *BrowserConnection, action string, params map[string]any, timeoutMs int) (json.RawMessage, error) {
	// A tab frozen by a native dialog would only time out: say why instead.
	if err := dialogBlocked(bc, action, params); err != nil {
		return nil, err
	}
	if codeActions[action] && !bc.canRunCode() {
		bc.mu.Lock()
		name := bc.name
		bc.mu.Unlock()
		return nil, errNoCodeExec(name, action)
	}
	id := strconv.FormatInt(nextID.Add(1), 10)
	resultCh := make(chan json.RawMessage, 1)
	errCh := make(chan error, 1)

	timer := time.AfterFunc(time.Duration(timeoutMs)*time.Millisecond, func() {
		pendingMu.Lock()
		if p, ok := pending[id]; ok {
			delete(pending, id)
			p.errCh <- fmt.Errorf("timeout after %dms: %s", timeoutMs, action)
		}
		pendingMu.Unlock()
	})

	req := &pendingRequest{resultCh: resultCh, errCh: errCh, timer: timer}
	pendingMu.Lock()
	pending[id] = req
	pendingMu.Unlock()

	msg, _ := json.Marshal(map[string]any{"id": id, "action": action, "params": params})
	bc.mu.Lock()
	err := bc.conn.WriteMessage(websocket.TextMessage, msg)
	bc.mu.Unlock()
	if err != nil {
		timer.Stop()
		pendingMu.Lock()
		delete(pending, id)
		pendingMu.Unlock()
		return nil, fmt.Errorf("websocket write error: %w", err)
	}

	select {
	case result := <-resultCh:
		return result, nil
	case err := <-errCh:
		return nil, err
	}
}

// sendViaRelay forwards a command through the relay connection to the daemon.
func sendViaRelay(action string, params map[string]any, timeoutMs int) (json.RawMessage, error) {
	relayMu.Lock()
	conn := relayConn
	relayMu.Unlock()
	if conn == nil {
		return nil, errors.New("Not connected to daemon. Waiting for reconnect.")
	}

	id := strconv.FormatInt(nextID.Add(1), 10)
	resultCh := make(chan json.RawMessage, 1)
	errCh := make(chan error, 1)

	timer := time.AfterFunc(time.Duration(timeoutMs)*time.Millisecond, func() {
		pendingMu.Lock()
		if p, ok := pending[id]; ok {
			delete(pending, id)
			p.errCh <- fmt.Errorf("timeout after %dms: %s (via relay)", timeoutMs, action)
		}
		pendingMu.Unlock()
	})

	req := &pendingRequest{resultCh: resultCh, errCh: errCh, timer: timer}
	pendingMu.Lock()
	pending[id] = req
	pendingMu.Unlock()

	msg, _ := json.Marshal(map[string]any{
		"id":      id,
		"action":  action,
		"params":  params,
		"timeout": timeoutMs,
	})
	relayMu.Lock()
	err := conn.WriteMessage(websocket.TextMessage, msg)
	relayMu.Unlock()
	if err != nil {
		timer.Stop()
		pendingMu.Lock()
		delete(pending, id)
		pendingMu.Unlock()
		return nil, fmt.Errorf("relay write error: %w", err)
	}

	select {
	case result := <-resultCh:
		return result, nil
	case err := <-errCh:
		return nil, err
	}
}

// send routes a command to the browser(s), either via relay or directly.
func send(action string, params map[string]any, timeoutMs ...int) (json.RawMessage, error) {
	timeout := 30000
	if len(timeoutMs) > 0 {
		timeout = timeoutMs[0]
	}

	// A Firefox tab frozen by a prompt the BiDi channel saw (bidi_dialogs.go)
	// would only time out: say why instead, before and during the call.
	if err := bidiDialogBlocked(action, params); err != nil {
		return nil, err
	}
	return withBiDiPromptWatch(action, params, func() (json.RawMessage, error) {
		if useRelay {
			return sendViaRelay(action, params, timeout)
		}
		return sendDirect(action, params, timeout)
	})
}

// sendDirect routes a command directly to browsers (daemon mode or in-process fallback).
func sendDirect(action string, params map[string]any, timeout int) (json.RawMessage, error) {
	// connection_status is answered by this process, not forwarded to a
	// browser — the extension has no such command. Handled here (before the
	// "no browser connected" error path) so a relay client's connection_status
	// reaches the daemon, where the browser WebSockets actually live.
	if action == "connection_status" {
		caller, _ := params["_client"].(map[string]any)
		return connectionStatusJSON(caller), nil
	}

	// Clone params before mutating: a caller may pass one map across several
	// concurrent send() calls (handleDescribe fans out exactly this way), and
	// writing _clientLabel/_clientHue into a shared map is a data race. The
	// clone also covers the nil case — ranging a nil map yields no entries.
	merged := make(map[string]any, len(params)+2)
	for k, v := range params {
		merged[k] = v
	}
	params = merged

	// Ensure every outgoing command carries client-attribution metadata so the
	// extension popup can attribute it. The relay handler may have already
	// attached _clientLabel; only fill it from our session if absent.
	if _, ok := params["_clientLabel"]; !ok {
		if lbl := getSessionLabel(); lbl != "" {
			params["_clientLabel"] = lbl
		}
		// Locally-originated command (in-process mode): attach the rest of
		// our identity too. Relayed commands keep whatever the daemon's
		// relay handler attached, so an older relay never gets mislabelled
		// with the daemon's own identity.
		if _, ok := params["_clientType"]; !ok {
			if t := getSessionType(); t != "" {
				params["_clientType"] = t
			}
		}
		if _, ok := params["_clientName"]; !ok {
			params["_clientName"] = getSessionDisplayName()
		}
	}
	// Default hue: brand. In-process mode = single agent = brand orange.
	// (Relay mode sets _clientHue at the relay handler.)
	if _, ok := params["_clientHue"]; !ok {
		params["_clientHue"] = brandHue
	}
	// In-process mode: this process is the agent's own server.
	if _, ok := params["_client"]; !ok {
		params["_client"] = localClientStamp()
	}
	// Opting out of the browser's approval prompt is the host's decision, so
	// only the daemon sets it — never a relay client or an agent argument.
	// rawArgs and the relay handler both drop this key on the way in.
	if approvalSkipped() {
		params["_skipApproval"] = true
	}
	open := getOpenBrowsers()
	if len(open) == 0 {
		// Try auto-launching a browser (never just to ask for approval).
		if browserConfig != nil && browserConfig.AutoLaunch && action != "approve_agent" {
			if _, err := launchBrowser(false); err != nil {
				logger.Printf("Auto-launch failed: %v", err)
			} else {
				open = getOpenBrowsers()
			}
		}
	}
	if len(open) == 0 {
		return nil, fmt.Errorf("No browser extension connected to turboweb daemon on port %d", wsPort)
	}

	// list_tabs: query all browsers, merge results
	if action == "list_tabs" {
		return sendListTabs(open, timeout, params)
	}
	if action == "approve_agent" {
		return sendApproveAgent(open, params, timeout)
	}

	// Tab management addresses tabs through its own arguments, not tabId.
	switch action {
	case "open_tab":
		return sendOpenTab(open, params, timeout)
	case "move_tabs", "close_tabs", "group_tabs", "ungroup_tabs":
		return sendTabSet(open, action, params, timeout)
	}

	// If tabId specified, route to owning browser
	if tabIDRaw, ok := params["tabId"]; ok && tabIDRaw != nil {
		key, tabID, ok := parseTabRef(tabIDRaw)
		if !ok {
			return nil, fmt.Errorf("Invalid tabId %v: use an id from list_tabs, e.g. \"zen-3f9a1c2b:42\"", tabIDRaw)
		}
		// The extension only knows its own numeric IDs.
		params["tabId"] = tabID
		if key != "" {
			for _, bc := range open {
				if bc.instanceKey() == key {
					return sendTo(bc, action, params, timeout)
				}
			}
			return nil, fmt.Errorf("Tab %v: that browser is not connected; run list_tabs for current ids", tabIDRaw)
		}
		return sendToTab(open, tabID, action, params, timeout)
	}

	// No tabId — use first browser
	return sendTo(open[0], action, params, timeout)
}

// sendListTabs fans out list_tabs to all browsers and merges results.
//
// params carries who is asking (the _client stamp). The daemon's own cache
// refreshes pass internalParams instead.
//
// When the caller is an agent and every browser failed, the failures are
// returned rather than swallowed: a denial comes back as an error from the
// extension, and reporting it as an empty tab list would tell the agent the
// browser is merely empty — leaving it no reason to stop. Internal refreshes
// stay non-fatal, because nobody is waiting on their result.
func sendListTabs(open []*BrowserConnection, timeout int, params map[string]any) (json.RawMessage, error) {
	type result struct {
		tabs []json.RawMessage
	}
	results := make([]result, len(open))
	errs := make([]string, len(open))
	var wg sync.WaitGroup

	for i, bc := range open {
		wg.Add(1)
		go func(i int, bc *BrowserConnection) {
			defer wg.Done()
			raw, err := sendTo(bc, "list_tabs", params, timeout)
			if err != nil {
				errs[i] = bc.tabPrefix() + ": " + err.Error()
				return
			}
			var tabs []map[string]any
			if json.Unmarshal(raw, &tabs) == nil {
				// Replace the cache wholesale so closed tabs don't linger and
				// look like they exist in two browsers.
				owned := make(map[int]bool, len(tabs))
				prefix := bc.tabPrefix()
				bc.mu.Lock()
				name := bc.name
				bc.mu.Unlock()
				out := make([]json.RawMessage, 0, len(tabs))
				for _, tab := range tabs {
					id := toInt(tab["id"])
					active, _ := tab["active"].(bool)
					owned[id] = active
					tab["id"] = prefix + ":" + strconv.Itoa(id)
					bc.prefixGroupID(tab)
					tab["browser"] = name
					b, _ := json.Marshal(tab)
					out = append(out, b)
				}
				bc.mu.Lock()
				bc.tabIDs = owned
				bc.mu.Unlock()
				results[i] = result{tabs: out}
			}
		}(i, bc)
	}
	wg.Wait()

	// Refresh browser names in case the on-connect goroutine hasn't resolved yet.
	for _, bc := range open {
		go func(bc *BrowserConnection) {
			bc.mu.Lock()
			named := bc.namedByHello
			bc.mu.Unlock()
			if named {
				return // the hello's name is authoritative (a Zen page looks like Firefox)
			}
			raw, err := sendTo(bc, "execute_js", internalParams("code", jsBrowserFingerprint), 3000)
			if err != nil {
				return
			}
			var resp struct {
				Result string `json:"result"`
			}
			if json.Unmarshal(raw, &resp) == nil {
				ua := resp.Result
				bc.mu.Lock()
				switch {
				case contains(ua, "Zen"):
					bc.name = "Zen"
				case contains(ua, "Arc"):
					bc.name = "Arc"
				case contains(ua, "Brave"):
					bc.name = "Brave"
				case contains(ua, "Edg"):
					bc.name = "Edge"
				case contains(ua, "Firefox"):
					bc.name = "Firefox"
				case contains(ua, "Chrome"):
					bc.name = "Chrome"
				}
				bc.mu.Unlock()
			}
		}(bc)
	}

	// Merge all tabs
	var all []json.RawMessage
	for _, r := range results {
		all = append(all, r.tabs...)
	}
	if len(all) == 0 && params["_internal"] != true {
		var failed []string
		for _, e := range errs {
			if e != "" {
				failed = append(failed, e)
			}
		}
		if len(failed) > 0 {
			return nil, fmt.Errorf("%s", strings.Join(failed, "; "))
		}
	}
	merged, _ := json.Marshal(all)
	return merged, nil
}

// owners returns the browsers whose last list_tabs included tabID.
func owners(open []*BrowserConnection, tabID int) []*BrowserConnection {
	var out []*BrowserConnection
	for _, bc := range open {
		bc.mu.Lock()
		_, owns := bc.tabIDs[tabID]
		bc.mu.Unlock()
		if owns {
			out = append(out, bc)
		}
	}
	return out
}

// sendToTab routes a command addressed by a bare numeric tab ID. Each browser
// numbers its tabs independently, so a bare ID is only usable when exactly one
// browser has it; otherwise the caller must use a prefixed ref from list_tabs.
func sendToTab(open []*BrowserConnection, tabID int, action string, params map[string]any, timeout int) (json.RawMessage, error) {
	found := owners(open, tabID)
	if len(found) == 0 && len(open) > 1 {
		// Stale or empty cache: refresh it rather than guess.
		if _, err := sendListTabs(open, timeout, internalParams()); err == nil {
			found = owners(open, tabID)
		}
	}
	switch len(found) {
	case 1:
		return sendTo(found[0], action, params, timeout)
	case 0:
	default:
		refs := make([]string, len(found))
		for i, bc := range found {
			refs[i] = strconv.Quote(bc.tabRef(tabID))
		}
		return nil, fmt.Errorf("Tab %d exists in more than one browser: pass %s instead", tabID, strings.Join(refs, " or "))
	}
	// Not cached — try each browser; first success wins.
	for _, bc := range open {
		result, err := sendTo(bc, action, params, timeout)
		if err != nil {
			if contains(err.Error(), "No tab") || contains(err.Error(), "Cannot access") {
				continue
			}
			return nil, err
		}
		bc.mu.Lock()
		bc.tabIDs[tabID] = false // cache ownership; active state unknown until next list_tabs
		bc.mu.Unlock()
		return result, nil
	}
	return nil, fmt.Errorf("Tab %d not found in any connected browser", tabID)
}

// notifyBrowsersChanged tells MCP sessions that the set of browsers, or what
// they can do, changed. Relay clients get a push; an in-process MCP server
// re-checks directly. Sessions use it to hide or show the code tools.
func notifyBrowsersChanged() {
	msg, _ := json.Marshal(map[string]any{"type": "browsers_changed"})
	relayClientsMu.Lock()
	targets := make([]*relayClientInfo, 0, len(relayClients))
	for _, c := range relayClients {
		targets = append(targets, c)
	}
	relayClientsMu.Unlock()
	for _, c := range targets {
		if c.writeMu == nil {
			continue
		}
		c.writeMu.Lock()
		_ = c.conn.WriteMessage(websocket.TextMessage, msg)
		c.writeMu.Unlock()
	}
	if mcpServer != nil {
		go browsersChanged()
	}
}
