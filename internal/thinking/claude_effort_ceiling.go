package thinking

import (
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// exceedsClaudeEffortCeiling reports whether level is a known effort above the
// highest level a native Claude model declares in the catalog.
//
// Claude clients raise effort on their own (Claude Code compacts with "max"), so
// a catalog that stops lower is a ceiling to clamp to, not a reason to fail the
// request. Unknown efforts and gaps below the ceiling are not covered here and
// keep strict validation.
func exceedsClaudeEffortCeiling(level ThinkingLevel, modelInfo *registry.ModelInfo) bool {
	if IsUserDefinedModel(modelInfo) || modelInfo.Thinking == nil || !strings.EqualFold(strings.TrimSpace(modelInfo.Type), "claude") {
		return false
	}
	ceiling := -1
	for _, supported := range modelInfo.Thinking.Levels {
		ceiling = max(ceiling, levelIndex(strings.TrimSpace(supported)))
	}
	return ceiling >= 0 && levelIndex(string(level)) > ceiling
}

// clampClaudeEffortDoc lowers every effort in a native Claude request that is
// above the model's catalog ceiling: the top-level output_config.effort and any
// mid-conversation effort directives. It covers requests that skip
// ValidateConfig, such as an effort sent without a thinking block.
func clampClaudeEffortDoc(doc *ojson.Doc, modelInfo *registry.ModelInfo) bool {
	if !exceedsClaudeEffortCeiling(LevelMax, modelInfo) {
		return false // The catalog allows the highest effort, so nothing can exceed it.
	}
	paths := []string{"output_config.effort"}
	if messages := doc.Get("messages"); messages.IsArray() {
		index := 0
		messages.ForEach(func(_, message ojson.Result) bool {
			if strings.EqualFold(strings.TrimSpace(message.Get("role").String()), "system") && message.Get("output_config.effort").Exists() {
				paths = append(paths, "messages."+strconv.Itoa(index)+".output_config.effort")
			}
			index++
			return true
		})
	}
	modified := false
	for _, path := range paths {
		effort := doc.Get(path)
		if effort.Type != ojson.String {
			continue
		}
		level := ThinkingLevel(strings.ToLower(strings.TrimSpace(effort.String())))
		if exceedsClaudeEffortCeiling(level, modelInfo) && doc.Set(path, string(ClampLevel(level, modelInfo, "claude"))) == nil {
			modified = true
		}
	}
	return modified
}
