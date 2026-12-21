package thinking_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/claude"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/codex"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/openai"
)

func claudeCeilingModel(id string, levels ...string) *registry.ModelInfo {
	return &registry.ModelInfo{ID: id, Type: "claude", Thinking: &registry.ThinkingSupport{DynamicAllowed: true, Levels: levels}}
}

// Claude Code compaction sends effort "max" to models whose local catalog stops
// at xhigh. That failed with HTTP 400 `level "max" not supported, valid levels:
// low, medium, high, xhigh` instead of clamping to the catalog ceiling.
func TestApplyThinking_ClaudeEffortAboveCeilingClamps(t *testing.T) {
	xhighCap := []string{"low", "medium", "high", "xhigh"}
	highCap := []string{"low", "medium", "high"}
	const compaction = `{"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"max"}}`
	for _, tt := range []struct {
		name       string
		model      string
		suffix     string
		levels     []string
		body       string
		wantEffort string
	}{
		{name: "opus 5.6 compaction", model: "claude-opus-5-6", levels: xhighCap, body: compaction, wantEffort: "xhigh"},
		{name: "sonnet 5.6 compaction", model: "claude-sonnet-5-6", levels: xhighCap, body: compaction, wantEffort: "xhigh"},
		{name: "without display", model: "claude-opus-5-6", levels: xhighCap, body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}`, wantEffort: "xhigh"},
		{name: "enabled without budget", model: "claude-opus-5-6", levels: xhighCap, body: `{"thinking":{"type":"enabled"},"output_config":{"effort":"max"}}`, wantEffort: "xhigh"},
		{name: "mixed case", model: "claude-opus-5-6", levels: xhighCap, body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":" MAX "}}`, wantEffort: "xhigh"},
		{name: "model suffix", model: "claude-opus-5-6", suffix: "(max)", levels: xhighCap, body: `{"messages":[]}`, wantEffort: "xhigh"},
		{name: "max on high cap", model: "claude-high-cap", levels: highCap, body: compaction, wantEffort: "high"},
		{name: "xhigh on high cap", model: "claude-high-cap", levels: highCap, body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`, wantEffort: "high"},
		{name: "supported xhigh unchanged", model: "claude-opus-5-6", levels: xhighCap, body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`, wantEffort: "xhigh"},
		{name: "supported low unchanged", model: "claude-opus-5-6", levels: xhighCap, body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}}`, wantEffort: "low"},
		{name: "supported max unchanged", model: "claude-opus-5-5", levels: append([]string{"max"}, xhighCap...), body: compaction, wantEffort: "max"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := claudeCeilingModel(tt.model, tt.levels...)
			reg := registry.GetGlobalRegistry()
			clientID := "test-claude-ceiling-" + tt.name
			reg.RegisterClient(clientID, "claude", []*registry.ModelInfo{info})
			t.Cleanup(func() { reg.UnregisterClient(clientID) })

			body := []byte(tt.body)
			model := tt.model + tt.suffix
			for source, apply := range map[string]func() ([]byte, error){
				"registry": func() ([]byte, error) { return thinking.ApplyThinking(body, model, "claude", "claude", "claude") },
				"bound": func() ([]byte, error) {
					return thinking.ApplyThinkingWithModelInfo(body, body, model, "claude", "claude", "claude", info)
				},
			} {
				out, err := apply()
				if err != nil {
					t.Fatalf("%s: unexpected error: %v", source, err)
				}
				if got := ojson.GetBytes(out, "output_config.effort").String(); got != tt.wantEffort {
					t.Fatalf("%s: output_config.effort = %q, want %q; body=%s", source, got, tt.wantEffort, out)
				}
				if got := ojson.GetBytes(out, "thinking.type").String(); got != "adaptive" {
					t.Fatalf("%s: thinking.type = %q, want adaptive; body=%s", source, got, out)
				}
				if got, want := ojson.GetBytes(out, "thinking.display").String(), ojson.GetBytes(body, "thinking.display").String(); got != want {
					t.Fatalf("%s: thinking.display = %q, want %q; body=%s", source, got, want, out)
				}
			}
		})
	}
}

// Requests that skip validation must not carry an effort above the ceiling
// upstream, and must otherwise keep their original shape.
func TestApplyThinking_ClaudePassthroughEffortRespectsCeiling(t *testing.T) {
	capped := claudeCeilingModel("claude-opus-5-6", "low", "medium", "high", "xhigh")
	uncapped := claudeCeilingModel("claude-opus-5-5", "low", "medium", "high", "xhigh", "max")
	userDefined := claudeCeilingModel("claude-custom", "low", "medium", "high")
	userDefined.UserDefined = true
	const directives = `{"messages":[{"role":"system","content":[],"output_config":{"effort":"max"}},{"role":"user","content":"hi","output_config":{"effort":"max"}},{"role":"system","content":[],"output_config":{"effort":"low"}}]}`
	for _, tt := range []struct {
		name string
		info *registry.ModelInfo
		body string
		want string
	}{
		{name: "no thinking block", info: capped, body: `{"output_config":{"effort":"max"}}`, want: `{"output_config":{"effort":"xhigh"}}`},
		{name: "null thinking", info: capped, body: `{"thinking":null,"output_config":{"effort":"max"}}`, want: `{"thinking":null,"output_config":{"effort":"xhigh"}}`},
		{name: "unhandled thinking type", info: capped, body: `{"thinking":{"type":"between_tools"},"output_config":{"effort":"max"}}`, want: `{"thinking":{"type":"between_tools"},"output_config":{"effort":"xhigh"}}`},
		{
			name: "mid-conversation directives", info: capped, body: directives,
			want: `{"messages":[{"role":"system","content":[],"output_config":{"effort":"xhigh"}},{"role":"user","content":"hi","output_config":{"effort":"max"}},{"role":"system","content":[],"output_config":{"effort":"low"}}]}`,
		},
		{name: "supported effort", info: capped, body: `{"output_config":{"effort":"high"}}`, want: `{"output_config":{"effort":"high"}}`},
		{name: "unknown effort is left to upstream", info: capped, body: `{"output_config":{"effort":"bogus"}}`, want: `{"output_config":{"effort":"bogus"}}`},
		{name: "non-string effort", info: capped, body: `{"output_config":{"effort":123}}`, want: `{"output_config":{"effort":123}}`},
		{name: "catalog allows max", info: uncapped, body: directives, want: directives},
		{name: "user-defined model", info: userDefined, body: `{"output_config":{"effort":"max"}}`, want: `{"output_config":{"effort":"max"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			out, err := thinking.ApplyThinkingWithModelInfo(body, body, tt.info.ID, "claude", "claude", "claude", tt.info)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(out) != tt.want {
				t.Fatalf("body = %s, want %s", out, tt.want)
			}
		})
	}
}

// Clamping only covers known Claude efforts above the ceiling. Everything else
// that was rejected with HTTP 400 stays rejected.
func TestApplyThinking_EffortCeilingKeepsStrictRejections(t *testing.T) {
	codex := &registry.ModelInfo{ID: "gpt-test", Type: "codex", Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh"}}}
	claude := claudeCeilingModel("claude-opus-5-6", "low", "medium", "high", "xhigh")
	for _, tt := range []struct {
		name   string
		info   *registry.ModelInfo
		format string
		to     string
		body   string
	}{
		{name: "claude unknown effort", info: claude, format: "claude", to: "claude", body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"bogus"}}`},
		{name: "claude ultra", info: claude, format: "claude", to: "claude", body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"ultra"}}`},
		{name: "claude below the floor", info: claude, format: "claude", to: "claude", body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"minimal"}}`},
		{
			name: "claude gap below the ceiling", info: claudeCeilingModel("claude-opus-4-6", "low", "medium", "high", "max"),
			format: "claude", to: "claude", body: `{"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"}}`,
		},
		{name: "codex max", info: codex, format: "codex", to: "codex", body: `{"reasoning":{"effort":"max"}}`},
		{name: "codex ultra", info: codex, format: "codex", to: "codex", body: `{"reasoning":{"effort":"ultra"}}`},
		{name: "openai max", info: codex, format: "openai", to: "openai", body: `{"reasoning_effort":"max"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(tt.body)
			_, err := thinking.ApplyThinkingWithModelInfo(body, body, tt.info.ID, tt.format, tt.to, tt.to, tt.info)
			var thinkingErr *thinking.ThinkingError
			if !errors.As(err, &thinkingErr) || thinkingErr.Code != thinking.ErrLevelNotSupported || thinkingErr.StatusCode() != http.StatusBadRequest {
				t.Fatalf("error = %v, want HTTP 400 %s", err, thinking.ErrLevelNotSupported)
			}
		})
	}
}
