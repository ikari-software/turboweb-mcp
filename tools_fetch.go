package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// page_fetch (turboweb-ai5.2) issues HTTP requests from inside the page, so
// they carry the page's origin and session cookies. It replaces execute_js
// snippets that called a site's private endpoints, downloaded datasheets as
// base64, or fetched and DOMParser-walked other pages. The extension runs
// fixed request logic driven by these data fields; it never evaluates code.

const (
	pageFetchDefaultTimeoutMs = 30000
	pageFetchMaxTimeoutMs     = 300000
	pageFetchMaxBatch         = 200
	pageFetchSaveMaxBytes     = 52428800 // 50 MB, the extension's hard cap
	pageFetchMaxToolTimeoutMs = 600000
)

var (
	pageFetchMethods       = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}
	pageFetchCredentials   = []string{"include", "same-origin", "omit"}
	pageFetchResponseTypes = []string{"text", "json", "base64", "headers"}
)

func registerFetchTools(s *server.MCPServer) {
	addTool(s,
		mcp.NewTool("page_fetch",
			mcp.WithDescription(
				"Make an HTTP request FROM the page, with the page's origin and session cookies "+
					"(logged-in, past bot checks) — for a site's private endpoints (e.g. a quote/price API), "+
					"downloading a file the session can see, or fetching and parsing other pages. "+
					"Body: give at most one of `body` (raw string), `form` (urlencoded pairs) or "+
					"`formFrom` (serialize a page form exactly as it would submit, like jQuery $.serialize(), "+
					"then apply `overrides`; null deletes a field). With GET, form pairs go in the query string. "+
					"`saveTo` writes the response bytes to a file on the MCP host and returns its sha256 "+
					"instead of the body. `select` parses an HTML response and returns matching elements. "+
					"Batch: `requests` is a list of per-request objects that inherit every top-level field "+
					"they leave out; `delayMs` spaces request starts and `concurrency` caps parallelism. "+
					"Cross-origin requests are subject to CORS like any page request.",
			),
			mcp.WithString("url", mcp.Description("Request URL; relative URLs resolve against the page. Optional with formFrom on a <form> (defaults to its action).")),
			mcp.WithString("method", mcp.Description("HTTP method (default GET, or POST when a body/form/formFrom is given)")),
			mcp.WithObject("headers", mcp.Description("Request headers as {name: value}")),
			mcp.WithString("body", mcp.Description("Raw request body string (e.g. JSON). Set Content-Type in headers yourself.")),
			mcp.WithObject("form", mcp.Description("Fields sent application/x-www-form-urlencoded: {name: value | [values]}")),
			mcp.WithObject("formFrom", mcp.Description(
				"Serialize a page form: {selector: CSS of a <form> or a container of fields (default \"form\"), "+
					"overrides: {name: value | [values] | null}}. null removes the field.")),
			mcp.WithString("credentials", mcp.Description("Cookie policy: include (default), same-origin, omit"),
				mcp.Enum(pageFetchCredentials...)),
			mcp.WithString("responseType", mcp.Description(
				"text (default), json (parsed), base64 (binary-safe), headers (status and headers only, body skipped)"),
				mcp.Enum(pageFetchResponseTypes...)),
			mcp.WithNumber("maxBytes", mcp.Description("Cap on body bytes read (default 1 MB; with saveTo default and max 50 MB). The result says truncated:true when cut.")),
			mcp.WithNumber("timeoutMs", mcp.Description("Per-request timeout in ms (default 30000, max 300000)")),
			mcp.WithString("saveTo", mcp.Description(
				"Absolute path on the MCP server host to write the response body to (~ expanded; the "+
					"directory must exist). Returns savedTo, bytes and sha256 instead of the body. "+
					"Non-2xx responses are not written.")),
			mcp.WithObject("select", mcp.Description(
				"Parse an HTML response: {selector, attrs: [names] (default all), limit (default 50)}. "+
					"Returns {count, items:[{tag, text, attrs}]} with href/src resolved to absolute URLs, instead of the body.")),
			mcp.WithArray("requests", mcp.Description(
				"Batch mode: up to 200 request objects (same fields as above, including saveTo). "+
					"Returns {count, failed, results:[{index, …}]}; one failure does not stop the rest."),
				mcp.Items(map[string]any{"type": "object"})),
			mcp.WithNumber("delayMs", mcp.Description("Batch: minimum gap between request starts (default 0)")),
			mcp.WithNumber("concurrency", mcp.Description("Batch: requests in flight at once (default 1)")),
			tabIDParam(),
			frameOpt(),
		),
		handlePageFetch,
	)
}

// pageFetchValidate validates one request spec (top-level or batch item) and
// returns the saveTo path it asked for, already resolved, or "".
func pageFetchValidate(spec map[string]any, label string) (string, error) {
	n := 0
	for _, k := range []string{"body", "form", "formFrom"} {
		if v, ok := spec[k]; ok && v != nil {
			n++
		}
	}
	if n > 1 {
		return "", fmt.Errorf("%sgive only one of body, form, formFrom", label)
	}
	if m := toString(spec["method"]); m != "" && !slices.Contains(pageFetchMethods, strings.ToUpper(m)) {
		return "", fmt.Errorf("%smethod %q is not one of %s", label, m, strings.Join(pageFetchMethods, ", "))
	}
	if c := toString(spec["credentials"]); c != "" && !slices.Contains(pageFetchCredentials, c) {
		return "", fmt.Errorf("%scredentials must be one of %s", label, strings.Join(pageFetchCredentials, ", "))
	}
	if r := toString(spec["responseType"]); r != "" && !slices.Contains(pageFetchResponseTypes, r) {
		return "", fmt.Errorf("%sresponseType must be one of %s", label, strings.Join(pageFetchResponseTypes, ", "))
	}
	if ff, ok := spec["formFrom"]; ok && ff != nil {
		if _, isObj := ff.(map[string]any); !isObj {
			return "", fmt.Errorf("%sformFrom must be an object {selector, overrides}", label)
		}
	}
	if sel, ok := spec["select"]; ok && sel != nil {
		m, isObj := sel.(map[string]any)
		if !isObj || toString(m["selector"]) == "" {
			return "", fmt.Errorf("%sselect must be an object with a selector", label)
		}
	}
	raw := toString(spec["saveTo"])
	if raw == "" {
		return "", nil
	}
	if spec["select"] != nil {
		return "", fmt.Errorf("%ssaveTo and select cannot be combined", label)
	}
	path, err := resolveSavePath(raw)
	if err != nil {
		return "", fmt.Errorf("%ssaveTo: %v", label, err)
	}
	return path, nil
}

// resolveSavePath expands ~, requires an absolute path and an existing parent
// directory, and refuses to write over a directory.
func resolveSavePath(s string) (string, error) {
	if s == "~" || strings.HasPrefix(s, "~/") {
		home, _ := os.UserHomeDir()
		if home == "" {
			return "", fmt.Errorf("cannot expand ~ (no $HOME)")
		}
		s = filepath.Join(home, strings.TrimPrefix(s, "~"))
	}
	if !filepath.IsAbs(s) {
		return "", fmt.Errorf("must be an absolute path on the MCP server host (got %q)", s)
	}
	s = filepath.Clean(s)
	dir, err := os.Stat(filepath.Dir(s))
	if err != nil || !dir.IsDir() {
		return "", fmt.Errorf("directory %s does not exist", filepath.Dir(s))
	}
	if info, err := os.Stat(s); err == nil && info.IsDir() {
		return "", fmt.Errorf("%s is a directory", s)
	}
	return s, nil
}

// pageFetchForSave rewrites a spec that saves to disk: the bytes must come
// back base64 and may be larger than the default inline cap.
func pageFetchForSave(spec map[string]any) {
	delete(spec, "saveTo")
	spec["responseType"] = "base64"
	if _, ok := spec["maxBytes"]; !ok {
		spec["maxBytes"] = pageFetchSaveMaxBytes
	}
}

// pageFetchSave writes one response's base64 body to path and replaces the
// body in the result with savedTo/bytes/sha256. Non-2xx responses are kept
// off disk so an HTML error page never lands in a .pdf.
func pageFetchSave(res map[string]any, path string) {
	if _, failed := res["error"]; failed {
		return
	}
	b64, _ := res["base64"].(string)
	delete(res, "base64")
	status := toInt(res["status"])
	if status < 200 || status > 299 {
		res["saveSkipped"] = fmt.Sprintf("HTTP %d: not written to %s", status, path)
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		res["saveError"] = "decode: " + err.Error()
		return
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		res["saveError"] = err.Error()
		return
	}
	sum := sha256.Sum256(data)
	res["savedTo"] = path
	res["bytes"] = len(data)
	res["sha256"] = hex.EncodeToString(sum[:])
}

func pageFetchTimeout(args map[string]any, batch int) int {
	per := getInt(args, "timeoutMs", pageFetchDefaultTimeoutMs)
	if per <= 0 {
		per = pageFetchDefaultTimeoutMs
	}
	if per > pageFetchMaxTimeoutMs {
		per = pageFetchMaxTimeoutMs
	}
	total := per + 5000
	if batch > 0 {
		conc := getInt(args, "concurrency", 1)
		if conc < 1 {
			conc = 1
		}
		waves := (batch + conc - 1) / conc
		total = per*waves + getInt(args, "delayMs", 0)*batch + 5000
	}
	if total > pageFetchMaxToolTimeoutMs {
		total = pageFetchMaxToolTimeoutMs
	}
	return total
}

func handlePageFetch(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args := req.GetArguments()
	fwd := rawArgs(args)

	reqs, isBatch := args["requests"]
	if !isBatch || reqs == nil {
		if toString(args["url"]) == "" && args["formFrom"] == nil {
			return mcp.NewToolResultError("url is required (or formFrom on a <form>, which defaults to its action)"), nil
		}
		savePath, err := pageFetchValidate(args, "")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if savePath != "" {
			pageFetchForSave(fwd)
		}
		raw, err := send("page_fetch", fwd, pageFetchTimeout(args, 0))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if savePath == "" {
			return mcp.NewToolResultText(string(raw)), nil
		}
		var res map[string]any
		if err := json.Unmarshal(raw, &res); err != nil {
			return mcp.NewToolResultError("page_fetch: unreadable extension reply: " + err.Error()), nil
		}
		pageFetchSave(res, savePath)
		return textResult(res)
	}

	list, ok := reqs.([]any)
	if !ok || len(list) == 0 {
		return mcp.NewToolResultError("requests must be a non-empty array of request objects"), nil
	}
	if len(list) > pageFetchMaxBatch {
		return mcp.NewToolResultError(fmt.Sprintf("requests: at most %d per call (got %d)", pageFetchMaxBatch, len(list))), nil
	}
	// Top-level fields are defaults for every item: validate them, and
	// resolve a top-level saveTo per item rather than sharing one file.
	defaults := map[string]any{}
	for k, v := range args {
		if k != "requests" && k != "delayMs" && k != "concurrency" && k != "intent" && k != "tabId" && k != "frame" {
			defaults[k] = v
		}
	}
	if toString(defaults["saveTo"]) != "" {
		return mcp.NewToolResultError("saveTo must be set per item in requests[], not at the top level"), nil
	}
	savePaths := make([]string, len(list))
	items := make([]any, len(list))
	for i, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return mcp.NewToolResultError(fmt.Sprintf("requests[%d] must be an object", i)), nil
		}
		merged := map[string]any{}
		for k, v := range defaults {
			merged[k] = v
		}
		for k, v := range m {
			merged[k] = v
		}
		label := fmt.Sprintf("requests[%d]: ", i)
		if toString(merged["url"]) == "" && merged["formFrom"] == nil {
			return mcp.NewToolResultError(label + "url is required"), nil
		}
		path, err := pageFetchValidate(merged, label)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		item := map[string]any{}
		for k, v := range m {
			if !reservedParam(k) {
				item[k] = v
			}
		}
		if path != "" {
			savePaths[i] = path
			pageFetchForSave(item)
		}
		items[i] = item
	}
	fwd["requests"] = items
	raw, err := send("page_fetch", fwd, pageFetchTimeout(args, len(list)))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if !slices.ContainsFunc(savePaths, func(p string) bool { return p != "" }) {
		return mcp.NewToolResultText(string(raw)), nil
	}
	var res struct {
		Count   int              `json:"count"`
		Failed  int              `json:"failed"`
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return mcp.NewToolResultError("page_fetch: unreadable extension reply: " + err.Error()), nil
	}
	for _, r := range res.Results {
		i := toInt(r["index"])
		if i >= 0 && i < len(savePaths) && savePaths[i] != "" {
			pageFetchSave(r, savePaths[i])
		}
	}
	return textResult(res)
}
