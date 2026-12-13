package connectors

import "testing"

func TestSuggestsConnector(t *testing.T) {
	const id = "81a97be9-e9ce-4d4c-82c7-04c38496c1d8"
	cases := []struct {
		given string
		want  bool
	}{
		{"git", false},
		{"custom-connector", true},
		{"Custom Connectors", true},
		{"81a97be9-0000-0000-0000-000000000000", true},
		{"81a97e0f-6627-4f1b-bae1-3d954956374c", true},
		{"157dc2e9-f284-4801-9a2b-edef89276ad0", false},
		{"81a9", false},
		{"", false},
	}
	for _, c := range cases {
		if got := suggestsConnector(c.given, id, "custom-connector", "Custom Connectors"); got != c.want {
			t.Errorf("suggestsConnector(%q) = %v, want %v", c.given, got, c.want)
		}
	}
}
