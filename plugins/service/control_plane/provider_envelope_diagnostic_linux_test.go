//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// This only uses an existing independently signed synthetic test approval,
// existing enrolled lock/sequence and exact protected opaque fixture. It
// creates no source DB, new fixture artifacts, baseline, policy, key or
// enrollment. A PUT occurs only under the separate explicit reconcile mode
// and only after authoritative authorized absence. The same approved bytes
// are retained; there is never a generate/restore fallback.
func TestDiagnoseIsolatedKiloRecoveryEnvelope(t *testing.T) {
	mode := providerEnv("DIAGNOSE")
	if mode != "inspect-isolated-key-envelope-v1" && mode != "reconcile-isolated-key-envelope-v1" {
		t.Skip("explicit existing isolated synthetic envelope diagnostic required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	p, _, _, err := readProviderFixtureApproval()
	if err != nil {
		t.Fatal("envelope action=fixture_preflight status=0 class=invalid_signed_fixture")
	}
	scope, wrapped, _, err := providerOpaqueArtifacts(p)
	if err != nil {
		t.Fatal("envelope action=fixture_preflight status=0 class=invalid_opaque_fixture")
	}
	defer clear(wrapped)
	expected := snapshotstream.KeyEnvelopeScope{Purpose: "snapshot", KeyScope: scope, EnvelopeSHA256: p.EnvelopeSHA256}
	report := func(action string, err error) {
		status, class := snapshotstream.KeyEnvelopeDiagnostic(err)
		t.Logf("envelope action=%s status=%d class=%s", action, status, class)
	}
	entered := false
	err = withProviderFixtureSession(ctx, p, func(session *nodeclient.Session) error {
		entered = true
		transport, err := nodeclient.NewSessionKeyEnvelopeTransport(session)
		if err != nil {
			report("transport_preflight", err)
			return err
		}
		got, err := transport.Read(ctx, expected)
		report("read_key_envelope", err)
		if err == nil {
			same := bytes.Equal(got, wrapped)
			clear(got)
			if !same {
				t.Log("envelope action=read_key_envelope status=200 class=fixture_mismatch")
				return errors.New("fixture mismatch")
			}
			return nil
		}
		if !errors.Is(err, snapshotstream.ErrKeyEnvelopeAbsent) {
			return err
		}
		if mode != "reconcile-isolated-key-envelope-v1" {
			return nil
		}
		if _, err := transport.Publish(ctx, expected, wrapped); err != nil {
			report("store_key_envelope", err)
			return err
		}
		report("store_key_envelope", nil)
		got, err = transport.Read(ctx, expected)
		report("read_key_envelope", err)
		if err != nil {
			return err
		}
		same := bytes.Equal(got, wrapped)
		clear(got)
		if !same {
			t.Log("envelope action=read_key_envelope status=200 class=fixture_mismatch")
			return errors.New("fixture mismatch")
		}
		return nil
	})
	if err != nil {
		if !entered {
			t.Log("envelope action=session_preflight status=0 class=protected_session_unavailable")
		}
		t.Fatal("isolated envelope diagnostic failed; see safe action/status/class above")
	}
}
