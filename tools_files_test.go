package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestResolveHostPath_RejectsRelative(t *testing.T) {
	_, _, err := resolveHostPath("relative/path.txt", "local_file_path")
	if err == nil {
		t.Fatal("expected error for relative path")
	}
	if !strings.Contains(err.Error(), "absolute") {
		t.Errorf("error %q should mention 'absolute'", err)
	}
}

func TestResolveHostPath_RejectsEmpty(t *testing.T) {
	_, _, err := resolveHostPath("", "local_file_path")
	if err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestResolveHostPath_RejectsMissing(t *testing.T) {
	_, _, err := resolveHostPath("/nonexistent/turboweb/missing.file", "local_file_path")
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestResolveHostPath_RejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	_, _, err := resolveHostPath(dir, "local_file_path")
	if err == nil {
		t.Fatal("expected error for directory")
	}
	if !strings.Contains(err.Error(), "directory") {
		t.Errorf("error %q should mention 'directory'", err)
	}
}

func TestResolveHostPath_AcceptsRegularFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	resolved, info, err := resolveHostPath(p, "local_file_path")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if info.Size() != 4 {
		t.Errorf("size = %d, want 4", info.Size())
	}
	if !filepath.IsAbs(resolved) {
		t.Errorf("resolved path %q is not absolute", resolved)
	}
}

func TestResolveHostPath_ResolvesSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(real, []byte("payload"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	resolved, _, err := resolveHostPath(link, "local_file_path")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// EvalSymlinks must collapse the link to its target.
	realResolved, _ := filepath.EvalSymlinks(real)
	if resolved != realResolved {
		t.Errorf("resolved = %q, want symlink target %q", resolved, realResolved)
	}
}

func TestSniffMimeType(t *testing.T) {
	tests := []struct {
		name     string
		override string
		path     string
		want     string // substring expected in result
	}{
		{"override wins", "application/x-custom", "/tmp/file.txt", "application/x-custom"},
		{"pdf by extension", "", "/tmp/report.pdf", "application/pdf"},
		{"png by extension", "", "/tmp/img.png", "image/png"},
		{"unknown extension falls back", "", "/tmp/blob.zzzqqq", "application/octet-stream"},
		{"no extension falls back", "", "/tmp/noext", "application/octet-stream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sniffMimeType(tt.override, tt.path)
			if !strings.Contains(got, tt.want) {
				t.Errorf("sniffMimeType(%q, %q) = %q, want to contain %q",
					tt.override, tt.path, got, tt.want)
			}
		})
	}
}

// --- frame + bytes-through-the-extension (turboweb-ai5.6) ---

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return p
}

// echoedParams runs h against the echo mock browser and returns the action
// and params the extension received.
func echoedParams(t *testing.T, h func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) (string, map[string]any, *mcp.CallToolResult) {
	t.Helper()
	var action string
	var params map[string]any
	var res *mcp.CallToolResult
	withMockBrowser(t, echoHandler, func() {
		r, err := h(context.Background(), reqWith(args))
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		res = r
		if r.IsError {
			return
		}
		var got struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(extractText(t, r)), &got); err != nil {
			t.Fatalf("parse: %v", err)
		}
		action, params = got.Action, got.Params
	})
	return action, params, res
}

func TestSetInputFiles_ForwardsFrameAndFallbackGrants(t *testing.T) {
	p := writeTemp(t, "board.zip", []byte("PK\x03\x04"))
	action, params, res := echoedParams(t, handleSetInputFiles, map[string]any{
		"selector": "input[type=file]", "files": []any{p}, "frame": "#win_open_ifm", "tabId": 3,
	})
	if res.IsError {
		t.Fatalf("unexpected error result: %s", extractText(t, res))
	}
	if action != "set_input_files" {
		t.Fatalf("action = %q", action)
	}
	if params["frame"] != "#win_open_ifm" {
		t.Errorf("frame not forwarded: %v", params["frame"])
	}
	grants, _ := params["fileGrants"].([]any)
	if len(grants) != 1 {
		t.Fatalf("want 1 fallback grant, got %v", params["fileGrants"])
	}
	g := grants[0].(map[string]any)
	if g["fileName"] != "board.zip" || g["fileToken"] == "" || g["size"].(float64) != 4 {
		t.Errorf("bad grant: %v", g)
	}
	if params["fileHostPort"] == nil {
		t.Error("fileHostPort missing")
	}
}

func TestDragDropFile_MultipleFiles(t *testing.T) {
	a := writeTemp(t, "a.csv", []byte("x,y"))
	b := writeTemp(t, "b.txt", []byte("hello"))
	action, params, res := echoedParams(t, handleDragDropFile, map[string]any{
		"selector": ".dz", "files": []any{a, b}, "frame": "#dlg",
	})
	if res.IsError {
		t.Fatalf("unexpected error result: %s", extractText(t, res))
	}
	if action != "drag_drop_file" {
		t.Fatalf("action = %q", action)
	}
	grants, _ := params["fileGrants"].([]any)
	if len(grants) != 2 {
		t.Fatalf("want 2 grants, got %v", params["fileGrants"])
	}
	if grants[1].(map[string]any)["fileName"] != "b.txt" {
		t.Errorf("second grant = %v", grants[1])
	}
	if params["frame"] != "#dlg" {
		t.Errorf("frame not forwarded: %v", params["frame"])
	}
	if _, leaked := params["files"]; leaked {
		t.Error("host paths must not be forwarded to the extension")
	}
	// Legacy single-file fields mirror the first grant.
	if params["fileName"] != "a.csv" || params["fileToken"] != grants[0].(map[string]any)["fileToken"] {
		t.Errorf("legacy fields = %v / %v", params["fileName"], params["fileToken"])
	}
}

func TestDragDropFile_SingleFileStillWorks(t *testing.T) {
	p := writeTemp(t, "pic.png", []byte{0x89, 'P', 'N', 'G'})
	_, params, res := echoedParams(t, handleDragDropFile, map[string]any{
		"selector": ".dz", "localFilePath": p,
	})
	if res.IsError {
		t.Fatalf("unexpected error result: %s", extractText(t, res))
	}
	if params["mimeType"] != "image/png" {
		t.Errorf("mimeType = %v", params["mimeType"])
	}
	if _, leaked := params["localFilePath"]; leaked {
		t.Error("localFilePath must not be forwarded")
	}
}

func TestDragDropFile_RejectsBothPathForms(t *testing.T) {
	p := writeTemp(t, "a.txt", []byte("a"))
	res, err := handleDragDropFile(context.Background(), reqWith(map[string]any{
		"selector": ".dz", "localFilePath": p, "files": []any{p},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(extractText(t, res), "not both") {
		t.Errorf("want 'not both' error, got %q", extractText(t, res))
	}
}

func TestFileGrantsFor_RejectsOverCap(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.bin")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse file: no real disk use.
	if err := f.Truncate(maxExtensionFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := fileGrantsFor([]string{p}, ""); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("want byte-limit error, got %v", err)
	}
}

// --- capture_page inlineResources (turboweb-ai5.10) ---

func TestHandleCapturePage_ForwardsInlineOptionsAndReportsResources(t *testing.T) {
	var gotParams map[string]any
	handler := func(msg map[string]any) map[string]any {
		gotParams, _ = msg["params"].(map[string]any)
		return map[string]any{"result": map[string]any{
			"url": "https://x.test/", "title": "X", "html": "<html><body>hi</body></html>",
			"resources": map[string]any{"css": 2, "img": 5, "skipped": 1},
		}}
	}
	out := filepath.Join(t.TempDir(), "cap.html")
	withMockBrowser(t, handler, func() {
		res, err := handleCapturePage(context.Background(), reqWith(map[string]any{
			"inlineResources": true, "maxTotalBytes": 1000, "stripScripts": true, "path": out,
		}))
		if err != nil || res.IsError {
			t.Fatalf("err=%v res=%v", err, res)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(extractText(t, res)), &got); err != nil {
			t.Fatal(err)
		}
		r, _ := got["resources"].(map[string]any)
		if r["img"].(float64) != 5 || r["skipped"].(float64) != 1 {
			t.Errorf("resources = %v", got["resources"])
		}
	})
	if gotParams["inlineResources"] != true || gotParams["maxTotalBytes"].(float64) != 1000 || gotParams["stripScripts"] != true {
		t.Errorf("params not forwarded: %v", gotParams)
	}
	if _, leaked := gotParams["path"]; leaked {
		t.Error("path must stay local")
	}
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), "hi") {
		t.Errorf("file not written: %q", b)
	}
}
