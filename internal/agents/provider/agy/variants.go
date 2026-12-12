package agy

import (
	"context"
	"slices"
	"strings"

	"github.com/yogasw/wick/internal/agents/provider"
)

// agy names its reasoning effort inside the model id
// ("gemini-4-neon-high") and refuses a separate --effort for those
// models. wick shows the base model and the effort as two picks, and
// joins them back into the CLI's id at spawn.
//
// modelEfforts lists the levels each base model ships, the first one
// being its default.
var modelEfforts = map[string][]string{
	"gemini-4-neon":     {"high", "medium"},
	"gemini-4-carbon":   {"high"},
	"gemini-4-hydrogen": {"high", "xhigh", "medium", "low"},
	"gemini-4-argon":    {"high"},
	"gemini-3.8-flash":  {"high", "medium"},
	"gemini-3.1-pro":    {"high"},
}

var effortLevels = []string{"none", "low", "medium", "high", "xhigh", "max"}

// noEffortModels take neither a suffix nor --effort.
var noEffortModels = map[string]bool{"gemini-pro-orchestrator": true}

// splitModel maps a picked id to its base model and the effort it already
// carries. ok is false for a model wick does not know.
func splitModel(id string) (base, effort string, ok bool) {
	if _, known := modelEfforts[id]; known {
		return id, "", true
	}
	if i := strings.LastIndex(id, "-"); i > 0 {
		b, e := id[:i], id[i+1:]
		if levels, known := modelEfforts[b]; known && slices.Contains(levels, e) {
			return b, e, true
		}
	}
	return id, "", false
}

// spawnModel is the --model value for a pick plus the session's effort,
// and whether --effort may still be passed (only for unknown models).
func spawnModel(model, effort string) (string, bool) {
	if model == "" || noEffortModels[model] {
		return model, model == ""
	}
	base, carried, ok := splitModel(model)
	if !ok {
		// An id that already names a level ("x-high") is a variant
		// agy refuses --effort for.
		if i := strings.LastIndex(model, "-"); i > 0 && slices.Contains(effortLevels, model[i+1:]) {
			return model, false
		}
		return model, true
	}
	levels := modelEfforts[base]
	pick := carried
	if effort != "" && slices.Contains(levels, effort) {
		pick = effort
	}
	if pick == "" {
		pick = levels[0]
	}
	return base + "-" + pick, false
}

var staticEffort = provider.StaticEffortResolver("agy --effort", "", "low", "medium", "high", "xhigh", "max")

// resolveEffort offers a known model's own levels, nothing for a model
// without effort, and the CLI's flag levels for anything else.
func resolveEffort(ctx context.Context, ins provider.Instance, modelID string) (provider.EffortCapabilities, error) {
	if noEffortModels[modelID] {
		return provider.EffortCapabilities{Source: "agy model"}, nil
	}
	if base, _, ok := splitModel(modelID); ok {
		levels := modelEfforts[base]
		opts := make([]provider.EffortOption, 0, len(levels))
		for _, l := range levels {
			opts = append(opts, provider.EffortOption{ID: l, Label: provider.EffortLabel(l)})
		}
		return provider.EffortCapabilities{Options: opts, Default: levels[0], Source: "agy model variants"}, nil
	}
	return staticEffort(ctx, ins, modelID)
}
