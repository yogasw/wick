package agy

import (
	"context"
	"slices"
	"strings"

	"github.com/yogasw/wick/internal/agents/provider"
)

// agy names its reasoning effort inside the model id
// ("gemini-4-hydrogen-high") and refuses a separate --effort for those
// models. Its live list (`agy models`, folded by provider.parseAgyModels)
// carries each model once with its levels as Variants; wick shows the
// model and the effort as two picks and joins them back at spawn.

var effortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// levelsFor is the effort levels agy lists for base, first = its default.
// Empty when the live list (not fetched yet, or no such model) says nothing.
func levelsFor(ins *provider.Instance, base string) []string {
	if ins == nil {
		return nil
	}
	for _, m := range provider.PeekCLIModels(*ins) {
		if m.ID == base {
			return m.Variants
		}
	}
	return nil
}

// defaultLevel prefers "high" (agy's own pick when it lists it), else the
// first listed level.
func defaultLevel(levels []string) string {
	if slices.Contains(levels, "high") {
		return "high"
	}
	return levels[0]
}

// spawnModel is the --model value for a pick plus the session's effort,
// and whether --effort may still be passed.
func spawnModel(ins *provider.Instance, model, effort string) (string, bool) {
	if model == "" {
		return "", true
	}
	if levels := levelsFor(ins, model); len(levels) > 0 {
		pick := effort
		if !slices.Contains(levels, pick) {
			pick = defaultLevel(levels)
		}
		return model + "-" + pick, false
	}
	// An id that already names a level (an older pin, a typed id): agy
	// refuses --effort for it, so a different session effort swaps the
	// suffix when the live list knows that level, else the pin stays.
	if i := strings.LastIndex(model, "-"); i > 0 && slices.Contains(effortLevels, model[i+1:]) {
		base := model[:i]
		if levels := levelsFor(ins, base); effort != "" && slices.Contains(levels, effort) {
			return base + "-" + effort, false
		}
		return model, false
	}
	// A model listed without levels takes no effort at all.
	if ins != nil && listed(ins, model) {
		return model, false
	}
	return model, true
}

func listed(ins *provider.Instance, id string) bool {
	for _, m := range provider.PeekCLIModels(*ins) {
		if m.ID == id {
			return true
		}
	}
	return false
}

var staticEffort = provider.StaticEffortResolver("agy --effort", "", "low", "medium", "high", "xhigh", "max")

// resolveEffort offers the levels agy lists for the model, nothing for a
// listed model without levels, and the flag's levels for anything else.
func resolveEffort(ctx context.Context, ins provider.Instance, modelID string) (provider.EffortCapabilities, error) {
	base := modelID
	if i := strings.LastIndex(modelID, "-"); i > 0 && slices.Contains(effortLevels, modelID[i+1:]) && len(levelsFor(&ins, modelID[:i])) > 0 {
		base = modelID[:i]
	}
	if levels := levelsFor(&ins, base); len(levels) > 0 {
		// Weakest to strongest, whatever order the list came in.
		levels = slices.Clone(levels)
		slices.SortStableFunc(levels, func(a, b string) int {
			return slices.Index(effortLevels, a) - slices.Index(effortLevels, b)
		})
		opts := make([]provider.EffortOption, 0, len(levels))
		for _, l := range levels {
			opts = append(opts, provider.EffortOption{ID: l, Label: provider.EffortLabel(l)})
		}
		return provider.EffortCapabilities{Options: opts, Default: defaultLevel(levels), Source: "agy models"}, nil
	}
	if listed(&ins, modelID) {
		return provider.EffortCapabilities{Source: "agy models"}, nil
	}
	return staticEffort(ctx, ins, modelID)
}
