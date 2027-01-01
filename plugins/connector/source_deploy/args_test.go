package main

import (
	"reflect"
	"testing"
)

func TestResolveDeployArgs(t *testing.T) {
	const script = "https://raw.githubusercontent.com/yogasw/wick/develop/scripts/deploy-from-source.sh"
	cases := []struct {
		name, script, mode string
		saved, extra, want []string
		fail               bool
	}{
		{"Kilo profile", script, "", []string{"--src", "/tmp/source", "--ref", "old", "--low-resource", "--swap-mib", "640", "--before-build", "/hook", "--after-build", "/hook", "--force"}, []string{"--ref", "develop", "--force"}, []string{"--src", "/tmp/source", "--low-resource", "--swap-mib", "640", "--before-build", "/hook", "--after-build", "/hook", "--ref", "develop", "--force"}, false},
		{"replace hooks by phase", script, "merge", []string{"--before-build", "/old", "--after-build", "/after"}, []string{"--before-build", "/new", "--before-build", "/new", "--before-build", "/second"}, []string{"--after-build", "/after", "--before-build", "/new", "--before-build", "/second"}, false},
		{"duplicate saved flags", script, "", []string{"--ref", "old", "--ref", "develop", "--force", "--force"}, nil, []string{"--ref", "develop", "--force"}, false},
		{"preserve command and keys", script, "", []string{"plugins", "--branch", "old", "control_plane"}, []string{"--branch", "develop", "source_deploy"}, []string{"plugins", "control_plane", "--branch", "develop", "source_deploy"}, false},
		{"custom script unchanged", "/opt/deploy.sh", "", []string{"--ref", "old"}, []string{"--ref", "new"}, []string{"--ref", "old", "--ref", "new"}, false},
		{"custom explicit merge", "/opt/deploy.sh", "merge", []string{"--ref", "old"}, []string{"--ref", "new"}, []string{"--ref", "new"}, false},
		{"append explicit", script, "append", []string{"--ref", "old"}, []string{"--ref", "new"}, []string{"--ref", "old", "--ref", "new"}, false},
		{"replace all", script, "replace", []string{"--ref", "old", "--force"}, []string{"--ref", "new"}, []string{"--ref", "new"}, false},
		{"missing argument", script, "", nil, []string{"--ref", "--force"}, nil, true},
		{"unknown flag", script, "merge", nil, []string{"--custom", "value"}, nil, true},
		{"unknown mode", script, "invalid", nil, nil, nil, true},
		{"PowerShell unchanged", "https://raw.githubusercontent.com/yogasw/wick/develop/scripts/deploy-from-source.ps1", "", []string{"--ref", "old"}, []string{"--ref", "new"}, []string{"--ref", "old", "--ref", "new"}, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Profile backing storage must remain unchanged.
			before := append([]string(nil), tt.saved...)
			got, err := resolveDeployArgs(tt.script, tt.mode, tt.saved, tt.extra)
			if (err != nil) != tt.fail {
				t.Fatalf("error = %v, want failure %v", err, tt.fail)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("args = %q, want %q", got, tt.want)
			}
			if !reflect.DeepEqual(tt.saved, before) {
				t.Fatalf("profile mutated: %q", tt.saved)
			}
		})
	}
}
