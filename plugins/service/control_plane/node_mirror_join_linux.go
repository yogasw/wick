//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

var errMirrorJoin = errors.New("mirror_join_unavailable")

// mirrorJoinConfig derives the mirror follower config from the owner-approved,
// already verified R2 restore permit of this node (no operator-typed chain data).
func mirrorJoinConfig(p nodeclient.SignedJoinRestorePermit, receiptPath, receiptFingerprint, source, keyID, database, scratch string) (mirrorFollowerConfig, error) {
	i := p.Intent
	if i.SourceNode != source {
		return mirrorFollowerConfig{}, errors.New("mirror_join_source_mismatch")
	}
	c := mirrorFollowerConfig{Format: mirrorFollowerFormat, Workspace: i.Workspace, SourceNode: i.SourceNode, Dataset: i.Dataset, KeyID: keyID,
		GraphID: i.GraphID, PolicyEpoch: i.PolicyEpoch, RootReceiptSHA256: i.ReceiptDigest, ReceiptPublicPath: receiptPath,
		ReceiptFingerprint: receiptFingerprint, Database: database, Scratch: scratch}
	raw, err := json.Marshal(c)
	if err != nil {
		return mirrorFollowerConfig{}, errMirrorJoin
	}
	return parseMirrorFollowerConfig(raw)
}

func receiptKeyFingerprint(path string) (string, error) {
	raw, err := nodeRead(path, 4096)
	if err != nil {
		return "", errMirrorJoin
	}
	defer clear(raw)
	v, err := x509.ParsePKIXPublicKey(raw)
	k, ok := v.(*ecdsa.PublicKey)
	if err != nil || !ok || k.Curve != elliptic.P256() {
		return "", errMirrorJoin
	}
	return nodeclient.Fingerprint(k)
}

// runJoinCommand: control_plane join <source> -key-id K -database P -scratch D [-dry-run]
// After the owner-approved R2 restore, turns this node into a read-only mirror of
// <source> by writing the root-owned mirror follower config.
func runJoinCommand(args []string, out io.Writer) int {
	fail := func(e error) int { fmt.Fprintln(os.Stderr, "join:", e); return 1 }
	if len(args) < 1 || !syncReference.MatchString(args[0]) {
		return fail(errors.New("usage: control_plane join <source> -key-id K -database /path/wick.db -scratch /dir [-dry-run]"))
	}
	f := flag.NewFlagSet("join", flag.ContinueOnError)
	keyID, db, scratch := f.String("key-id", "", "source physical-delta key id"), f.String("database", "", "core database path"), f.String("scratch", "", "private scratch dir")
	dry := f.Bool("dry-run", false, "print the config, write nothing")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !syncReference.MatchString(*keyID) {
		return fail(errors.New("invalid join options"))
	}
	t, _, err := readR2JoinTrust()
	if err != nil {
		return fail(errors.New("mirror_join_restore_trust_missing: run the owner-approved Join restore first"))
	}
	raw, err := nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384)
	if err != nil {
		return fail(errors.New("mirror_join_restore_not_verified: R2 restore preview not verified yet"))
	}
	var p nodeclient.SignedJoinRestorePermit
	if json.Unmarshal(raw, &p) != nil {
		return fail(errMirrorJoin)
	}
	fp, err := receiptKeyFingerprint(t.ReceiptPublicPath)
	if err != nil {
		return fail(err)
	}
	c, err := mirrorJoinConfig(p, t.ReceiptPublicPath, fp, args[0], *keyID, *db, *scratch)
	if err != nil {
		return fail(err)
	}
	enc, _ := json.MarshalIndent(c, "", " ")
	if *dry {
		fmt.Fprintf(out, "%s\n(dry-run: would write %s)\n", enc, mirrorFollowerConfigPath)
		return 0
	}
	if os.Geteuid() != 0 {
		return fail(errors.New("mirror_join_requires_root: the follower config is root-owned"))
	}
	if err = os.MkdirAll(filepath.Dir(mirrorFollowerConfigPath), 0o755); err != nil {
		return fail(err)
	}
	tmp := mirrorFollowerConfigPath + ".pending"
	if err = os.WriteFile(tmp, enc, 0o600); err != nil || os.Rename(tmp, mirrorFollowerConfigPath) != nil {
		os.Remove(tmp)
		return fail(errMirrorJoin)
	}
	fmt.Fprintf(out, "Wrote %s. Next: restart the plugin (or wait one tick); the mirror then follows %s read-only (set %s=false for service control_plane to keep it off).\n", mirrorFollowerConfigPath, args[0], cfgMirrorRuntime)
	return 0
}
