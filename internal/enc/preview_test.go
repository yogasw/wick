package enc

import "testing"

func TestPreviewCredential(t *testing.T) {
	for _, tt := range []struct {
		name, value, status, mask string
	}{
		{"OpenAI key", "sk-example-LgA", "Stored", "sk-...LgA"},
		{"unicode characters", "ásø-middle-界é✓", "Stored", "ásø...界é✓"},
		{"empty", "", "Not configured", ""},
		{"blank", " \n ", "Not configured", ""},
		{"short", "12345678", "Stored", "••••••"},
		{"master ciphertext", MasterPrefix + "invalid", "Unavailable", ""},
		{"user ciphertext", " " + Prefix + "invalid", "Unavailable", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := PreviewCredential(tt.value)
			if got.Status != tt.status || got.Mask != tt.mask {
				t.Errorf("unexpected preview: %#v", got)
			}
		})
	}
}
