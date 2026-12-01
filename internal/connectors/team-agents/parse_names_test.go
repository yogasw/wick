package teamagents

import (
	"slices"
	"testing"
)

func TestParseNames(t *testing.T) {
	for raw, want := range map[string][]string{
		"":                 nil,
		"a, b ,,c":         {"a", "b", "c"},
		`["alpha","beta"]`: {"alpha", "beta"},
	} {
		got, err := ParseNames(raw)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseNames(%q) = %v, %v", raw, got, err)
		}
	}
	if _, err := ParseNames("[bad"); err == nil {
		t.Error("bad JSON accepted")
	}
}
