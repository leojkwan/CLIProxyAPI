package thinking_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/codex"
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/thinking/provider/xai"
)

func TestApplyThinkingNativeResponsesValidatesEffort(t *testing.T) {
	for _, model := range []string{"gpt-6-sol", "gpt-6.1-sol"} {
		for _, format := range []string{"openai-response", "codex"} {
			for _, tc := range []struct {
				name   string
				suffix string
				body   string
				want   string
			}{
				{
					name: "unsupported baseline uses minimum effort",
					body: `{"reasoning":{"effort":"none","summary":"auto","other":7},"input":[{"role":"user","content":"hi"}]}`,
					want: `{"reasoning":{"effort":"low","summary":"auto","other":7},"input":[{"role":"user","content":"hi"}]}`,
				},
				{
					name: "every update is validated without flattening the baseline",
					body: `{"reasoning":{"effort":"xhigh","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"none","other":7}},{"role":"user","content":"first"},{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"assistant","content":"reply"},{"type":"configuration_update","reasoning":{"effort":"none"}}]}`,
					want: `{"reasoning":{"effort":"xhigh","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"low","other":7}},{"role":"user","content":"first"},{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"assistant","content":"reply"},{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
				},
				{
					name: "update does not invent a baseline",
					body: `{"input":[{"type":"configuration_update","reasoning":{"effort":"none"}},{"role":"user","content":"hi"}]}`,
					want: `{"input":[{"type":"configuration_update","reasoning":{"effort":"low"}},{"role":"user","content":"hi"}]}`,
				},
				{
					name:   "suffix overrides baseline but updates are still validated",
					suffix: "(high)",
					body:   `{"reasoning":{"effort":"invalid","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"none"}}]}`,
					want:   `{"reasoning":{"effort":"high","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
				},
				{
					name:   "invalid suffix does not bypass effort validation",
					suffix: "(invalid)",
					body:   `{"reasoning":{"effort":"none"},"input":[{"type":"configuration_update","reasoning":{"effort":"none"}}]}`,
					want:   `{"reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"low"}}]}`,
				},
				{
					name: "auto uses the existing model fallback",
					body: `{"reasoning":{"effort":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"auto"}}]}`,
					want: `{"reasoning":{"effort":"medium"},"input":[{"type":"configuration_update","reasoning":{"effort":"medium"}}]}`,
				},
				{
					name: "supported efforts remain byte identical",
					body: `{ "reasoning": {"effort":"max", "summary":"auto"}, "input":[{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"configuration_update","reasoning":{"effort":"medium"}},{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"configuration_update","reasoning":{"effort":"xhigh"}},{"type":"configuration_update","reasoning":{"effort":"max"}}] }`,
				},
				{
					name: "missing effort remains absent",
					body: `{"reasoning":{"summary":"auto"},"input":[{"type":"configuration_update","tools":[]},{"role":"user","content":"hi"}]}`,
				},
			} {
				t.Run(model+"/"+format+"/"+tc.name, func(t *testing.T) {
					var info *registry.ModelInfo
					for _, candidate := range registry.GetCodexPlusModels() {
						if candidate.ID == model {
							info = candidate
							break
						}
					}
					if info == nil || !info.SupportConfigurationUpdate {
						t.Fatalf("missing native Responses model definition for %s", model)
					}
					got, errApply := thinking.ApplyThinkingWithModelInfo([]byte(tc.body), nil, model+tc.suffix, format, "codex", "codex", info)
					if errApply != nil {
						t.Fatalf("ApplyThinkingWithModelInfo() error = %v", errApply)
					}
					want := tc.want
					if want == "" {
						want = tc.body
					}
					if !bytes.Equal(got, []byte(want)) {
						t.Fatalf("body = %s, want %s", got, want)
					}
				})
			}
		}
	}
}

func TestApplyThinkingNativeResponsesRespectsModelCapabilities(t *testing.T) {
	const body = `{"reasoning":{"effort":"none","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"none"}}]}`
	for _, tc := range []struct {
		name        string
		thinking    *registry.ThinkingSupport
		userDefined bool
		want        string
	}{
		{
			name:     "none is a supported level",
			thinking: &registry.ThinkingSupport{Levels: []string{"none", "low", "high"}},
			want:     body,
		},
		{
			name:     "model permits zero effort",
			thinking: &registry.ThinkingSupport{ZeroAllowed: true, Levels: []string{"low", "high"}},
			want:     body,
		},
		{
			name: "missing thinking metadata remains opaque",
			want: body,
		},
		{
			name:     "missing levels remain opaque",
			thinking: &registry.ThinkingSupport{},
			want:     body,
		},
		{
			name:        "user defined capabilities remain opaque",
			thinking:    &registry.ThinkingSupport{Levels: []string{"low", "high"}},
			userDefined: true,
			want:        body,
		},
		{
			name:     "configured model uses its lowest level rather than a hardcoded low",
			thinking: &registry.ThinkingSupport{Levels: []string{"high", "medium"}},
			want:     `{"reasoning":{"effort":"medium","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"medium"}}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &registry.ModelInfo{ID: "opaque-route", Type: "codex", SupportConfigurationUpdate: true, Thinking: tc.thinking, UserDefined: tc.userDefined}
			got, errApply := thinking.ApplyThinkingWithModelInfo([]byte(body), nil, info.ID, "openai-response", "codex", "codex", info)
			if errApply != nil {
				t.Fatalf("ApplyThinkingWithModelInfo() error = %v", errApply)
			}
			if string(got) != tc.want {
				t.Fatalf("body = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNativeResponsesPreservesPersistentTimeline(t *testing.T) {
	info := &registry.ModelInfo{
		ID: "gpt-6.3-astra", SupportConfigurationUpdate: true,
		Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high"}, Modes: []string{"persistent"}},
	}
	const body = `{"reasoning":{"effort":"disabled","summary":"auto"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"user","content":"hi"},{"type":"configuration_update","reasoning":{"effort":"disabled","other":7}}]}`
	for _, format := range []string{"codex", "openai-response"} {
		got, err := thinking.ApplyThinkingWithModelInfo([]byte(body), nil, info.ID, format, "codex", "codex", info)
		if err != nil || string(got) != body {
			t.Fatalf("%s: got %s, error %v, want unchanged timeline", format, got, err)
		}
	}
}

func TestNativeResponsesPersistentEffortScope(t *testing.T) {
	const astra = "gpt-6.3-astra"
	const baseline = `{"reasoning":{"effort":"disabled"}}`
	const update = `{"reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`
	for _, tc := range []struct {
		name, model, mode, target, body string
	}{
		{"no modes", astra, "", "codex", baseline},
		{"missing persistent", astra, "ultra", "codex", update},
		{"other model baseline", "gpt-6.2-astra", "persistent", "codex", baseline},
		{"other model update", "gpt-6.2-astra", "persistent", "codex", update},
		{"other target", astra, "persistent", "xai", baseline},
		{"wrong case", astra, "persistent", "codex", `{"reasoning":{"effort":"Disabled"}}`},
		{"literal mode", astra, "persistent", "codex", `{"reasoning":{"effort":"persistent"}}`},
		{"invalid later update", astra, "persistent", "codex", `{"reasoning":{"effort":"disabled"},"input":[{"type":"configuration_update","reasoning":{"effort":"bogus"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			support := &registry.ThinkingSupport{Levels: []string{"low", "medium", "high", "xhigh", "max"}}
			if tc.mode != "" {
				support.Modes = []string{tc.mode}
			}
			info := &registry.ModelInfo{ID: tc.model, Thinking: support, SupportConfigurationUpdate: true}
			_, err := thinking.ApplyThinkingWithModelInfo([]byte(tc.body), nil, tc.model, "openai-response", tc.target, tc.target, info)
			var thinkingErr *thinking.ThinkingError
			if !errors.As(err, &thinkingErr) || thinkingErr.Code != thinking.ErrLevelNotSupported {
				t.Fatalf("error = %v, want ErrLevelNotSupported", err)
			}
		})
	}
}

func TestDisabledEffortRequiresNativePersistentAstra(t *testing.T) {
	const astra = "gpt-6.3-astra"
	listed := &registry.ThinkingSupport{Levels: []string{"high", "disabled"}}
	persistent := &registry.ThinkingSupport{Modes: []string{"persistent"}}
	for _, tc := range []struct {
		name, id, from string
		support        *registry.ThinkingSupport
		updates        bool
	}{
		{"missing metadata", astra, "codex", nil, true},
		{"empty levels", astra, "openai-response", &registry.ThinkingSupport{}, true},
		{"other model empty levels", "gpt-6.2-astra", "codex", &registry.ThinkingSupport{}, true},
		{"other model lists disabled", "gpt-6.2-astra", "codex", listed, true},
		{"astra lists disabled", astra, "codex", listed, true},
		{"no update support", astra, "codex", persistent, false},
		{"chat translated to codex", astra, "openai", listed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &registry.ModelInfo{ID: tc.id, Thinking: tc.support, SupportConfigurationUpdate: tc.updates}
			for _, body := range []string{
				`{"reasoning":{"effort":"disabled"}}`,
				`{"reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}},{"type":"configuration_update","reasoning":{"effort":"high"}}]}`,
			} {
				_, err := thinking.ApplyThinkingWithModelInfo([]byte(body), nil, info.ID, tc.from, "codex", "codex", info)
				var thinkingErr *thinking.ThinkingError
				if !errors.As(err, &thinkingErr) || thinkingErr.Code != thinking.ErrLevelNotSupported {
					t.Errorf("error = %v, want ErrLevelNotSupported for %s", err, body)
				}
			}
		})
	}
}

func TestDisabledEffortCannotBypassTranslation(t *testing.T) {
	info := &registry.ModelInfo{
		ID: "gpt-6.3-astra", SupportConfigurationUpdate: true,
		Thinking: &registry.ThinkingSupport{Levels: []string{"disabled", "high"}},
	}
	for _, tc := range []struct {
		name, from, source, suffix string
	}{
		{"original chat", "openai", `{"reasoning_effort":"disabled"}`, ""},
		{"original update", "codex", `{"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`, ""},
		{"suffix", "codex", "", "(disabled)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := thinking.ApplyThinkingWithModelInfo([]byte(`{"reasoning":{"effort":"high"}}`), []byte(tc.source), info.ID+tc.suffix, tc.from, "codex", "codex", info)
			var thinkingErr *thinking.ThinkingError
			if !errors.As(err, &thinkingErr) || thinkingErr.Code != thinking.ErrLevelNotSupported {
				t.Fatalf("error = %v, want ErrLevelNotSupported", err)
			}
		})
	}
}

func TestSDKTranslationCannotAuthorizeRawDisabledOnAlias(t *testing.T) {
	info := &registry.ModelInfo{ID: "alias", MetadataModelID: "gpt-6.3-astra", Thinking: &registry.ThinkingSupport{Modes: []string{"persistent"}}}
	raw := []byte(`{"reasoning":{"effort":"disabled"}}`)
	_, err := thinking.ApplyThinkingWithModelInfoAndSummary(raw, raw, info.ID, "openai-response", "codex", "codex", info, thinking.SummaryConfig{}, true)
	var thinkingErr *thinking.ThinkingError
	if !errors.As(err, &thinkingErr) || thinkingErr.Code != thinking.ErrLevelNotSupported {
		t.Fatalf("got %v, want reserved effort rejection", err)
	}
}
