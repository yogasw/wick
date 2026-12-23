//go:build linux && !android

package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestProviderFixturePrebaselineResumeGuard(t *testing.T) {
	ctx := t.Context()
	const id = "wick-provider-e2e-local-resume"
	var base string
	for _, candidate := range []string{"/tmp", "/dev/shm"} {
		var fs unix.Statfs_t
		if unix.Statfs(candidate, &fs) == nil && fs.Type == unix.TMPFS_MAGIC {
			dir, err := os.MkdirTemp(candidate, "provider-resume-test-")
			if err == nil {
				base = dir
				break
			}
		}
	}
	if base == "" {
		t.Skip("verified writable fixture tmpfs unavailable")
	}
	defer os.RemoveAll(base)
	for _, mode := range []string{"valid", "journal", "spool", "restore cipher", "recovery", "scratch", "unknown", "sidecar", "payload", "schema", "extra row", "physical byte", "hardlink", "symlink", "unapproved renewed approval"} {
		t.Run(mode, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, id)
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if !providerPrivatePersistentDir(root) {
				t.Skip("persistent synthetic fixture root unavailable")
			}
			scratchParent, err := os.MkdirTemp(base, "isolated-")
			if err != nil {
				t.Fatal(err)
			}
			scratch := filepath.Join(scratchParent, id+"-scratch")
			if err := os.Mkdir(scratch, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WICK_KILO_PROVIDER_FIXTURE_ROOT", root)
			t.Setenv("WICK_KILO_PROVIDER_FIXTURE_ID", id)
			t.Setenv("WICK_KILO_PROVIDER_USE_RENEWED_APPROVAL", "")
			p := providerFixtureApproval{Root: root, FixtureID: id, Scratch: scratch}
			// Approval signature checked by caller; this unit test addresses
			// only the exact pre-baseline local runtime artifact guard.
			for _, name := range []string{"fixture-recovery-private.bin", "fixture-key.envelope", "fixture-owner-public.der", "fixture-receipt-public.der", "fixture-approval.json", "fixture-owner-private.der", "fixture-approval-request.json"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte("isolated fixture placeholder"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			source, schema, err := providerFixtureDatabase(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			add := func(path string) {
				if err := os.WriteFile(path, []byte("unexpected"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "journal":
				add(filepath.Join(root, "journal", "unexpected-intent.json"))
			case "spool":
				add(filepath.Join(root, "spool", ".wick-baseline.lock"))
			case "restore cipher":
				add(filepath.Join(root, "restore-cipher", "partial"))
			case "recovery":
				if err := os.Mkdir(filepath.Join(root, "recovery", "detached"), 0700); err != nil {
					t.Fatal(err)
				}
			case "scratch":
				add(filepath.Join(scratch, "plaintext"))
			case "unknown":
				add(filepath.Join(root, "arbitrary"))
			case "sidecar":
				add(source + "-wal")
			case "payload", "schema", "extra row":
				db, err := sql.Open("sqlite", source)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "payload":
					_, err = db.Exec("UPDATE fixture SET payload=?", bytes.Repeat([]byte{1}, providerFixturePayload))
				case "schema":
					_, err = db.Exec("CREATE TABLE unexpected_secret(id INTEGER)")
				case "extra row":
					_, err = db.Exec("INSERT INTO fixture VALUES(2,'unexpected',zeroblob(10))")
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			case "physical byte":
				f, err := os.OpenFile(source, os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				at := int64(len(original) - 1)
				if _, err := f.WriteAt([]byte{original[at] ^ 1}, at); err != nil {
					t.Fatal(err)
				}
				f.Close()
			case "hardlink":
				if err := os.Link(source, filepath.Join(parent, "external-link")); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				external := filepath.Join(parent, "external.sqlite")
				if err := os.Rename(source, external); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, source); err != nil {
					t.Fatal(err)
				}
			case "unapproved renewed approval":
				add(filepath.Join(root, "fixture-resume-approval.json"))
			}
			gotPath, gotSchema, err := resumeProviderFixtureDatabase(ctx, p)
			if mode == "valid" {
				if err != nil || gotPath != source || gotSchema != schema {
					t.Fatalf("exact pre-baseline fixture refused: %v", err)
				}
				after, err := os.Stat(source)
				if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("synthetic source changed")
				}
				data, err := os.ReadFile(source)
				if err != nil || !bytes.Equal(original, data) {
					t.Fatal("synthetic source bytes changed")
				}
				if !providerResumeEmpty(scratch) {
					t.Fatal("scratch reference leaked")
				}
			} else if err == nil || gotPath != "" || gotSchema != "" {
				t.Fatal("non-pristine pre-baseline state accepted")
			}
		})
	}
}

func TestProviderFixtureRenewedScopeOnlyChangesValidity(t *testing.T) {
	prior := providerFixtureApproval{FixtureID: "wick-provider-e2e-local-renew", Root: "/fixture", Workspace: "test", NodeID: "node",
		StageBucket: "old-stage", ImmutableBucket: "old-immutable", MachineOrigin: "https://fixture.invalid", RecoveryFingerprint: "old-fp", EnvelopeSHA256: "old-digest", IssuedAt: 1, ExpiresAt: 901}
	next := prior
	next.IssuedAt = 2
	next.ExpiresAt = 902
	if !providerSameRenewedScope(prior, next) {
		t.Fatal("time-only exact renewal rejected")
	}
	for _, mutate := range []func(*providerFixtureApproval){
		func(v *providerFixtureApproval) { v.StageBucket = "changed" }, func(v *providerFixtureApproval) { v.RecoveryFingerprint = "changed" },
		func(v *providerFixtureApproval) { v.EnvelopeSHA256 = "changed" }, func(v *providerFixtureApproval) { v.NodeID = "changed" },
		func(v *providerFixtureApproval) { v.MachineOrigin = "https://other.invalid" }, func(v *providerFixtureApproval) { v.Root = "/changed" },
		func(v *providerFixtureApproval) { v.IssuedAt = 1 }, func(v *providerFixtureApproval) { v.ExpiresAt = 901 },
	} {
		changed := next
		mutate(&changed)
		if providerSameRenewedScope(prior, changed) {
			t.Fatal("fixture scope/validity mutation accepted")
		}
	}
}
