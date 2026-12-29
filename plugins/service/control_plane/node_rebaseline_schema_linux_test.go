//go:build linux && !android

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func TestRebaselineSchemaTriggerExactAndLegacy(t *testing.T) {
	old, target, other := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	drift := &sqlitepages.VerifiedSchemaDriftError{TargetSHA256: target}
	if !rebaselineSchemaTriggerAllowed(old, old, sqlitepages.ErrDeltaBudget) || !rebaselineSchemaTriggerAllowed(old, target, drift) {
		t.Fatal("exact legacy or drift trigger rejected")
	}
	for _, test := range []struct {
		target string
		err    error
	}{{old, drift}, {target, sqlitepages.ErrDeltaBudget}, {other, drift}, {target, sqlitepages.ErrVerifiedSchemaDrift}, {target, snapshot.ErrOfflineRestoreStructure}, {target, sqlitepages.ErrCapture}, {"", drift}} {
		if rebaselineSchemaTriggerAllowed(old, test.target, test.err) {
			t.Fatal("unverified schema trigger accepted")
		}
	}
	a := rebaselineSourceAnchor{Format: rebaselineSourceAnchorFormat}
	raw, e := json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(raw), "targetSchemaSHA256") || a.schemaTarget(old) != old {
		t.Fatal("legacy anchor wire changed")
	}
	a.TargetSchemaSHA256 = &target
	raw, e = json.Marshal(a)
	if e != nil {
		t.Fatal(e)
	}
	var got rebaselineSourceAnchor
	if !decodeCanonicalBaseline(raw, &got) || got.schemaTarget(old) != target {
		t.Fatal("exact target pin not retained")
	}
}

func TestRetrySchemaRetargetRejectsUnapprovedOrChangedEvidence(t *testing.T) {
	old, target, replacement := strings.Repeat("e", 64), strings.Repeat("7", 64), strings.Repeat("8", 64)
	for _, tc := range []string{"wrong-op", "wrong-prep", "wrong-old", "signed-old-target", "same-target", "cancelled", "fresh-denied", "prepared", "envelope", "proposal", "signed", "complete", "unknown", "race", "retained", "duplicate", "tampered-selection", "tampered-record"} {
		t.Run(tc, func(t *testing.T) {
			state := t.TempDir()
			if e := os.Chmod(state, 0700); e != nil {
				t.Fatal(e)
			}
			dir, lock, e := nodeState(state)
			if e != nil {
				t.Fatal(e)
			}
			defer dir.Close()
			defer lock.Close()
			cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: strings.Repeat("b", 64)}, digest: strings.Repeat("c", 64)}
			cfg.policy.Remote.BaselineManifestSHA256 = strings.Repeat("d", 64)
			cfg.policy.Remote.ExpiresAt = 500
			cfg.policy.Source.Capture.ExpectedSchema = old
			p := rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: strings.Repeat("a", 64), Workspace: "ws", NodeID: "node",
				GraphID: cfg.root.GraphID, PriorPhysicalProvisionSHA256: cfg.digest, PriorManifestSHA256: cfg.policy.Remote.BaselineManifestSHA256,
				PriorChain: cfg.policy.Remote.Chain, IssuedAt: 100, ExpiresAt: 200}
			raw, _ := json.Marshal(p)
			if e = retainRebaselineSchemaSelection(dir, cfg, p.OperationID, target); e != nil || nodePublish(dir, rebaselinePreparationFile, raw) != nil {
				t.Fatal("initial fixture", e)
			}
			previous, e := ensureRebaselineAttemptChild(dir, p.OperationID)
			if e != nil {
				t.Fatal(e)
			}
			defer previous.Close()
			r, e := recordExpiredRecovery(t.Context(), previous, p, target, func(_ context.Context, b []byte) (nodeclient.RebaselineExpiredRecovery, error) {
				d := nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: p.OperationID, PreparationSHA256: nodeclient.RebaselinePreparationSHA256(b)}
				if tc == "retained" {
					d.Status, d.ProposalSHA256 = "retained", strings.Repeat("f", 64)
				}
				return d, nil
			}, 200)
			if e != nil {
				t.Fatal(e)
			}
			attempt, e := resolveRebaselineAttempt(state, cfg)
			if e != nil {
				t.Fatal(e)
			}
			child, e := ensureRebaselineAttemptChild(dir, attempt.OperationID)
			if e != nil {
				t.Fatal(e)
			}
			defer child.Close()
			if tc != "retained" && retainRebaselineSchemaSelection(child, cfg, attempt.OperationID, target) != nil {
				t.Fatal("retain linked selection")
			}
			approval := rebaselineSchemaRetarget{attempt.OperationID, r.Decision.PreparationSHA256, target, replacement}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			calls := 0
			fresh := func(context.Context) error {
				calls++
				if tc == "fresh-denied" {
					return errors.New("changed native source or revoked anchor")
				}
				if tc == "race" {
					return nodePublish(child, rebaselineSourceProposalFile, []byte("unexpected concurrent evidence"))
				}
				return nil
			}
			switch tc {
			case "wrong-op":
				approval.OperationID = strings.Repeat("1", 64)
			case "wrong-prep":
				approval.PriorPreparationSHA256 = strings.Repeat("1", 64)
			case "wrong-old":
				approval.PreviousTargetSchemaSHA256 = old
			case "signed-old-target":
				approval.TargetSchemaSHA256 = old
			case "same-target":
				approval.TargetSchemaSHA256 = target
			case "cancelled":
				stop()
			case "prepared", "envelope", "proposal", "signed", "complete", "unknown":
				name := map[string]string{"prepared": rebaselinePreparationFile, "envelope": preparedBaselineEnvelopeFile, "proposal": rebaselineSourceProposalFile,
					"signed": productionBundleFile, "complete": rebaselineSourceCompletedFile, "unknown": "unrecognized-evidence"}[tc]
				if e = nodePublish(child, name, []byte("synthetic evidence")); e != nil {
					t.Fatal(e)
				}
			case "tampered-selection":
				// Local fixture only, never replace an actual retained marker.
				if e = os.WriteFile(filepath.Join(child.Name(), rebaselineSchemaSelectionFile), []byte("{}"), 0600); e != nil {
					t.Fatal(e)
				}
			case "duplicate", "tampered-record":
				if e = recordRetrySchemaRetarget(ctx, child, cfg, attempt, approval, fresh); e != nil {
					t.Fatal(e)
				}
				if tc == "tampered-record" {
					if e = os.WriteFile(filepath.Join(child.Name(), rebaselineSchemaRetargetFile), []byte("{}"), 0600); e != nil {
						t.Fatal(e)
					}
					if _, e = resolveRebaselineAttempt(state, cfg); e == nil {
						t.Fatal("tampered retarget accepted")
					}
				}
				calls = 0
			}
			if e = recordRetrySchemaRetarget(ctx, child, cfg, attempt, approval, fresh); e == nil {
				t.Fatal("unsafe retarget accepted")
			}
			wantCalls := 0
			if tc == "fresh-denied" || tc == "race" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("fresh check calls: %d want %d", calls, wantCalls)
			}
			if tc != "duplicate" && tc != "tampered-record" {
				if _, e = os.Lstat(filepath.Join(child.Name(), rebaselineSchemaRetargetFile)); !os.IsNotExist(e) {
					t.Fatal("unexpected retarget record", e)
				}
			}
			after, e := nodeRead(filepath.Join(state, rebaselinePreparationFile), 8192)
			if e != nil || string(after) != string(raw) {
				t.Fatal("old write fence changed", e)
			}
		})
	}
}

func TestRetrySchemaRetargetCatalogFenced(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if e := os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	source := filepath.Join(root, "synthetic.sqlite")
	db, e := sql.Open("sqlite", source)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("CREATE TABLE original(id INTEGER PRIMARY KEY)"); e != nil {
		t.Fatal(e)
	}
	old, e := snapshot.OfflineSchemaDigest(ctx, db)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("CREATE TABLE new_catalog(id INTEGER PRIMARY KEY)"); e != nil {
		t.Fatal(e)
	}
	target, e := snapshot.OfflineSchemaDigest(ctx, db)
	if e != nil || old == target {
		t.Fatal("catalog fixture", e)
	}
	if e = os.Chmod(source, 0600); e != nil {
		t.Fatal(e)
	}
	var st unix.Stat_t
	if e = unix.Lstat(source, &st); e != nil {
		t.Fatal(e)
	}
	p := nodeBaselinePolicy{Capture: snapshot.FullBaselineRequest{Source: source, ExpectedSchema: old}, SourceDevice: st.Dev, SourceInode: st.Ino, SourceUID: st.Uid}
	if e = checkRebaselineSourceSchema(ctx, p, target); e == nil {
		t.Fatal("unprovisioned source accepted")
	}
	if e = sqlitelifecycle.Provision(source); e != nil {
		t.Fatal(e)
	}
	if e = checkRebaselineSourceSchema(ctx, p, target); e == nil {
		t.Fatal("absent integrated core accepted")
	}
	core, e := sqlitelifecycle.AcquireCoreIfProvisioned(ctx, source)
	if e != nil || core == nil {
		t.Fatal("fixture core lease", e)
	}
	defer core.Close()
	if e = checkRebaselineSourceSchema(ctx, p, target); e != nil {
		t.Fatal("exact current catalog rejected", e)
	}
	if e = checkRebaselineSourceSchema(ctx, p, old); e == nil {
		t.Fatal("stale catalog accepted")
	}
	wrong := p
	wrong.SourceInode++
	if e = checkRebaselineSourceSchema(ctx, wrong, target); e == nil {
		t.Fatal("wrong signed inode accepted")
	}
	if _, e = db.Exec("CREATE INDEX new_index ON new_catalog(id)"); e != nil {
		t.Fatal(e)
	}
	if e = checkRebaselineSourceSchema(ctx, p, target); e == nil {
		t.Fatal("later catalog transition accepted")
	}
}
