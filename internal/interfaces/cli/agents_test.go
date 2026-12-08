package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/application"
	"github.com/thisham/kodingin/internal/domain/conversation"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/tool"
)

// selectorLLM implements llm.ModelSelector so /agents can list and switch
// agent backends without a network call.
type selectorLLM struct {
	replyLLM
	model string
	ids   []string
	err   error
}

func (s *selectorLLM) Model() string                                { return s.model }
func (s *selectorLLM) SetModel(m string)                            { s.model = m }
func (s *selectorLLM) ListModels(context.Context) ([]string, error) { return s.ids, s.err }

type fakeTool struct{ name string }

func (f fakeTool) Name() string                                         { return f.name }
func (f fakeTool) Description() string                                  { return "test tool" }
func (f fakeTool) Schema() json.RawMessage                              { return json.RawMessage(`{"type":"object"}`) }
func (f fakeTool) Dangerous() bool                                      { return false }
func (f fakeTool) Run(context.Context, json.RawMessage) (string, error) { return "ok", nil }

func newAgentsTestREPL(t *testing.T) (*REPL, *selectorLLM, *bytes.Buffer) {
	t.Helper()
	client := &selectorLLM{model: "hy4", ids: []string{"hy4", "gpt-5"}}
	a := application.NewAgent(client, tool.NewRegistry(fakeTool{"read_file"}, fakeTool{"write_file"}), conversation.New("sys"), 3)
	var out bytes.Buffer
	r := &REPL{agent: a, out: &out, model: "hy4", workdir: "/w"}
	return r, client, &out
}

func TestAgentsCommand(t *testing.T) {
	for _, tt := range []struct {
		name, line, want, notWant string
		wantModel                 string
	}{
		{
			name: "lists active agent and backends", line: "/agents",
			want: "Agents", wantModel: "hy4",
		},
		{
			name: "model alias lists too", line: "/model",
			want: "Available agent backends", wantModel: "hy4",
		},
		{
			name: "switches backend", line: "/agents gpt-5",
			want: "model → gpt-5", notWant: "Available agent backends", wantModel: "gpt-5",
		},
		{
			name: "model alias switches", line: "/model gpt-5",
			want: "model → gpt-5", notWant: "Available agent backends", wantModel: "gpt-5",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, client, out := newAgentsTestREPL(t)
			r.handleLine(context.Background(), tt.line)
			got := out.String()
			if !strings.Contains(got, tt.want) {
				t.Errorf("missing %q in:\n%s", tt.want, got)
			}
			if tt.notWant != "" && strings.Contains(got, tt.notWant) {
				t.Errorf("unexpected %q in:\n%s", tt.notWant, got)
			}
			if tt.wantModel != "" && (client.Model() != tt.wantModel || r.model != tt.wantModel) {
				t.Errorf("model = %s / %s, want %s", client.Model(), r.model, tt.wantModel)
			}
			if tt.line == "/agents" {
				for _, want := range []string{"kodingin", "(active)", "steps    3", "tools    read_file, write_file", "ask before writes and shell", green + "● " + reset + "hy4", "gpt-5"} {
					if !strings.Contains(got, want) {
						t.Errorf("missing %q in:\n%s", want, got)
					}
				}
			}
		})
	}
}

func TestAgentsCommandListError(t *testing.T) {
	r, client, out := newAgentsTestREPL(t)
	client.err = errors.New("gateway offline")
	r.handleLine(context.Background(), "/agents")
	got := out.String()
	for _, want := range []string{"Agents", "kodingin", "Available agent backends", "gateway offline"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestAgentsCommandWithoutSelector(t *testing.T) {
	var out bytes.Buffer
	a := application.NewAgent(replyLLM{"ok"}, tool.NewRegistry(), conversation.New("sys"), 3)
	r := &REPL{agent: a, out: &out, model: "m"}
	r.handleLine(context.Background(), "/agents")
	for _, want := range []string{"kodingin", "steps    3", "tools    none", "cannot be listed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestUnlimitedStepsCommands(t *testing.T) {
	for _, tt := range []struct {
		name, line string
		wantOn     bool
		want       string
	}{
		{"on", "/unlisteps-on", true, "unlimited steps: on (no 3-step cap"},
		{"off", "/unlisteps-off", false, "unlimited steps: off (cap 3 steps)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, _, out := newAgentsTestREPL(t)
			r.handleLine(context.Background(), tt.line)
			if r.agent.UnlimitedSteps() != tt.wantOn || !strings.Contains(out.String(), tt.want) {
				t.Fatalf("unlimited=%v, output:\n%s", r.agent.UnlimitedSteps(), out.String())
			}
			out.Reset()
			r.handleLine(context.Background(), "/status")
			wantLabel := "3"
			if tt.wantOn {
				wantLabel = "unlimited"
			}
			if !strings.Contains(out.String(), "Steps      "+wantLabel) {
				t.Fatalf("/status missing step state:\n%s", out.String())
			}
			out.Reset()
			r.handleLine(context.Background(), "/agents")
			if !strings.Contains(out.String(), "steps    "+wantLabel) {
				t.Fatalf("/agents missing step state:\n%s", out.String())
			}
		})
	}
}

func TestUnlimitedStepsToggleRoundTrip(t *testing.T) {
	r, _, out := newAgentsTestREPL(t)
	for _, line := range []string{"/unlisteps-on", "/unlisteps-off", "/unlisteps-on"} {
		r.handleLine(context.Background(), line)
	}
	if !r.agent.UnlimitedSteps() {
		t.Fatal("unlimited steps should be on after on/off/on")
	}
	if strings.Count(out.String(), "unlimited steps: on") != 2 {
		t.Fatalf("output:\n%s", out.String())
	}
}

func TestHelpListsNewCommands(t *testing.T) {
	r, _, out := newAgentsTestREPL(t)
	r.handleLine(context.Background(), "/help")
	for _, want := range []string{"/agents [id]", "/unlisteps-on", "/unlisteps-off"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in help:\n%s", want, out.String())
		}
	}
}

func TestCommandsWithoutAgent(t *testing.T) {
	var out bytes.Buffer
	r := &REPL{out: &out}
	for _, line := range []string{"/agents", "/unlisteps-on", "/unlisteps-off", "/status"} {
		out.Reset()
		r.handleLine(context.Background(), line)
		if !strings.Contains(out.String(), "no agent") && line != "/status" {
			t.Errorf("%s: missing nil-agent message:\n%s", line, out.String())
		}
	}
}

var _ llm.ModelSelector = (*selectorLLM)(nil)
