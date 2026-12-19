package manager

import (
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

func TestToolConfigFieldsRestrictTunnelPreviews(t *testing.T) {
	rows := []entity.Config{
		{Key: "openai_runtime_key", IsSecret: true, Value: "sk-example-LgA"},
		{Key: "openai_wick_token", IsSecret: true, Value: "wick_cenc_opaque"},
		{Key: "cloudflare_token", IsSecret: true, Value: "eyJexamplexyz"},
		{Key: "other_secret", IsSecret: true, Value: "other-example"},
	}
	for _, tc := range []struct {
		name, tool string
		admin      bool
		want       []string
	}{
		{"Tunnel admin", "tunnel", true, []string{"Stored · sk-...LgA", "Unavailable", "Stored · eyJ...xyz", ""}},
		{"Tunnel member", "tunnel", false, []string{"", "", "", ""}},
		{"other tool admin", "other", true, []string{"", "", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i, field := range toolConfigFields(tc.tool, rows, tc.admin) {
				if field.Value != "" || !field.HasValue {
					t.Errorf("unexpected secret edit value for %s", field.Key)
				}
				var preview string
				if field.SecretPreview != nil {
					preview = field.SecretPreview.Text()
				}
				if preview != tc.want[i] {
					t.Errorf("preview for %s = %q, want %q", field.Key, preview, tc.want[i])
				}
			}
		})
	}
}
