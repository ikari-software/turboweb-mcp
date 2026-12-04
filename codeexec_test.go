package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestCanRunCode(t *testing.T) {
	cases := []struct {
		name string
		bc   *BrowserConnection
		want bool
	}{
		{"extension older than caps", &BrowserConnection{}, true},
		{"private build", &BrowserConnection{caps: []string{capEval}, capsKnown: true}, true},
		{"AMO build", &BrowserConnection{caps: []string{}, capsKnown: true}, false},
	}
	for _, c := range cases {
		if got := c.bc.canRunCode(); got != c.want {
			t.Errorf("%s: canRunCode() = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSendToRefusesCodeActionsWithoutEval(t *testing.T) {
	bc := &BrowserConnection{name: "Zen", caps: []string{}, capsKnown: true}
	for action := range codeActions {
		_, err := sendTo(bc, action, nil, 1000)
		if err == nil {
			t.Fatalf("%s: want a refusal, got nil", action)
		}
		msg := err.Error()
		for _, want := range []string{action, "Zen", "addons.mozilla.org", "What to do:", "extract_text"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: refusal %q does not mention %q", action, msg, want)
			}
		}
	}
}

func TestCodeToolsVisibleFromStatus(t *testing.T) {
	cases := []struct {
		name string
		json string
		want bool
	}{
		{"nothing connected", `{"extensions":[]}`, true},
		{"unparseable", `nope`, true},
		{"only the AMO build", `{"extensions":[{"browser":"Zen","canRunCode":false}]}`, false},
		{"mixed", `{"extensions":[{"browser":"Zen","canRunCode":false},{"browser":"Chrome","canRunCode":true}]}`, true},
		{"private builds", `{"extensions":[{"browser":"Chrome","canRunCode":true}]}`, true},
	}
	for _, c := range cases {
		if got := codeToolsVisibleFromStatus(json.RawMessage(c.json)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func setCodeToolsVisible(t *testing.T, v bool) {
	t.Helper()
	codeExecState.Lock()
	prevV, prevT := codeExecState.visible, codeExecState.checked
	codeExecState.visible, codeExecState.checked = v, time.Now()
	codeExecState.Unlock()
	t.Cleanup(func() {
		codeExecState.Lock()
		codeExecState.visible, codeExecState.checked = prevV, prevT
		codeExecState.Unlock()
	})
}

func TestCodeToolFilter(t *testing.T) {
	all := []mcp.Tool{{Name: "click"}, {Name: "execute_js"}, {Name: "run_tool"}, {Name: "extract_text"}, {Name: "adapt_script"}}

	setCodeToolsVisible(t, false)
	got := codeToolFilter(context.Background(), all)
	var names []string
	for _, tl := range got {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "click,extract_text" {
		t.Errorf("hidden: got %v, want [click extract_text]", names)
	}
	if len(all) != 5 {
		t.Errorf("filter modified its input")
	}
	// A call names one tool: let it through so the handler refuses with guidance.
	if one := codeToolFilter(context.Background(), []mcp.Tool{{Name: "execute_js"}}); len(one) != 1 {
		t.Errorf("call-time check dropped execute_js; want it passed to the handler")
	}

	setCodeToolsVisible(t, true)
	if got := codeToolFilter(context.Background(), all); len(got) != len(all) {
		t.Errorf("visible: got %d tools, want %d", len(got), len(all))
	}
}
