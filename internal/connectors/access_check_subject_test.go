package connectors

import (
	"testing"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
)

func TestSubjectConfigFollowsTheSchema(t *testing.T) {
	mod := connector.Module{Configs: []entity.Config{
		{Key: "app_code"},
		{Key: "engine_tenant"},
		{Key: "engine_url"},
		{Key: "api_key", IsSecret: true},
		{Key: "token"},
		{Key: "unset"},
	}}
	got := subjectConfig(mod, map[string]string{
		"app_code":      "acme-app",
		"engine_tenant": "acme-app",
		"engine_url":    "https://engine.example.com",
		"api_key":       "s3cr3t",
		"token":         "wick_enc_abc",
		"undeclared":    "x",
	})
	want := map[string]string{"app_code": "acme-app", "engine_tenant": "acme-app", "engine_url": "https://engine.example.com"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
}
