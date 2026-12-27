package pluginhost

import (
	"testing"

	internalregistry "github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	modelmetadata "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog/metadata"
)

func TestRegistryModelToPluginModelKeepsDisableType(t *testing.T) {
	got := modelmetadata.ToPluginModel(&internalregistry.ModelInfo{
		ID:       "claude-sonnet-5-5",
		Thinking: &internalregistry.ThinkingSupport{Levels: []string{"low"}, DisableType: "between_tools"},
	})
	if got.Thinking == nil || got.Thinking.DisableType != "between_tools" {
		t.Fatalf("Thinking = %+v, want DisableType between_tools", got.Thinking)
	}
}

func TestRegistryModelToPluginModelClonesModes(t *testing.T) {
	support := &internalregistry.ThinkingSupport{Modes: []string{"persistent"}}
	got := modelmetadata.ToPluginModel(&internalregistry.ModelInfo{ID: "gpt-6.3-astra", Thinking: support})
	support.Modes[0] = "changed"
	if got.Thinking == nil || len(got.Thinking.Modes) != 1 || got.Thinking.Modes[0] != "persistent" {
		t.Fatalf("Thinking = %+v, want independent persistent mode", got.Thinking)
	}
}
