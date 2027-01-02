//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Root provisioning commands for automatic rebaseline and same-node
// validation. They only write the files the existing loaders already read
// (rebaseline-source-anchor.json, the Join trust file and its permit dir);
// every refusal names a reason code.
type rebaselineCLI struct {
	out        io.Writer
	isRoot     func() bool
	rootOwned  func(string) bool // loader rule for the anchor (root 0600, root-owned parents)
	anchorPath string
	home       string
	state      string
	source     func() (validationSource, error)
}

// validationSource: facts of the provisioned source node the validation key
// must be distinct from and scoped to.
type validationSource struct {
	Workspace, Node, Graph    string
	SourceRecoveryFingerprint string
	ReceiptPublicPath         string
	// ProvisioningExpiresAt: earliest signed expiry (unix seconds) of the
	// root trust/policy/custody. Informational; facts stay valid after it.
	ProvisioningExpiresAt int64
}

func defaultRebaselineCLI(out io.Writer) *rebaselineCLI {
	c := &rebaselineCLI{out: out, isRoot: func() bool { return os.Geteuid() == 0 }, rootOwned: rootOwnedRebaselinePath, anchorPath: rebaselineSourceAnchorPath}
	if home, e := os.UserHomeDir(); e == nil && canonicalNodePath(home) {
		c.home = home
		c.state = filepath.Join(home, ".local", "state", "wick-control-plane", "device")
	}
	c.source = func() (validationSource, error) {
		o := nodeOptions{state: c.state, credential: filepath.Join(c.home, ".config", "wick-control-plane", "device-key")}
		a, e := readBaselineRootAnchor(o)
		if e != nil {
			return validationSource{}, fmt.Errorf("validation_setup_source_unprovisioned: no verified physical source provisioning on this node (run as root on the source): %s", provisioningReason(e))
		}
		// Identity facts only: the root bundle's short issued/expires window
		// is not checked here (format, anchor, pins and signatures are).
		v, e := (&baselineProvisionedSource{o: o, anchor: a}).readFacts()
		if e != nil {
			return validationSource{}, fmt.Errorf("validation_setup_source_unprovisioned: source provisioning bundle does not verify: %s", provisioningReason(e))
		}
		return validationSource{Workspace: a.Workspace, Node: a.NodeID, Graph: a.GraphID, SourceRecoveryFingerprint: v.trust.RecoveryFingerprint, ReceiptPublicPath: v.trust.ReceiptPublicPath, ProvisioningExpiresAt: v.expiresAt()}, nil
	}
	return c
}

// runRebaselineCLI dispatches rebaseline-auto | validation-setup | rebaseline-status.
func runRebaselineCLI(cmd string, args []string, out io.Writer) int {
	return defaultRebaselineCLI(out).run(cmd, args)
}

func (c *rebaselineCLI) run(cmd string, args []string) int {
	var e error
	switch cmd {
	case "rebaseline-auto":
		e = c.auto(args)
	case "validation-setup":
		e = c.validationSetup(args)
	case "rebaseline-status":
		e = c.status(args)
	default:
		e = errors.New("usage: control_plane rebaseline-auto enable|disable | validation-setup | rebaseline-status")
	}
	if e != nil {
		fmt.Fprintln(os.Stderr, cmd+":", e)
		return 1
	}
	return 0
}

// readAnchor applies the loader's file rules (canonical path, root-owned 0600,
// canonical strict JSON, known format) and returns the file owner for rewrites.
func (c *rebaselineCLI) readAnchor() (rebaselineSourceAnchor, unix.Stat_t, error) {
	var a rebaselineSourceAnchor
	var st unix.Stat_t
	p := c.anchorPath
	if e := unix.Lstat(p, &st); errors.Is(e, unix.ENOENT) {
		return a, st, fmt.Errorf("rebaseline_anchor_missing: %s does not exist; provision the rebaseline source anchor first", p)
	} else if e != nil {
		return a, st, fmt.Errorf("rebaseline_anchor_unreadable: %v", e)
	}
	if !canonicalNodePath(p) {
		return a, st, fmt.Errorf("rebaseline_anchor_path_invalid: %s is not a canonical absolute path (no symlinks)", p)
	}
	if !c.rootOwned(p) {
		return a, st, fmt.Errorf("rebaseline_anchor_not_root_owned: %s must be a regular root-owned 0600 file under root-owned, non group/world-writable directories", p)
	}
	raw, e := nodeRead(p, 8192)
	if e != nil {
		return a, st, fmt.Errorf("rebaseline_anchor_unreadable: %v", e)
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &a) {
		return a, st, errors.New("rebaseline_anchor_invalid: not the canonical strict JSON encoding the loader requires")
	}
	if a.Format != rebaselineSourceAnchorFormat {
		return a, st, fmt.Errorf("rebaseline_anchor_format: want %s", rebaselineSourceAnchorFormat)
	}
	if a.Workspace == "" || a.SourceNode == "" || a.GraphID == "" ||
		!canonicalNodePath(a.WorkspaceRecoveryPublicPath) || !recoveryFingerprint.MatchString(a.WorkspaceRecoveryFingerprint) ||
		(a.TargetSchemaSHA256 != nil && !recoveryFingerprint.MatchString(*a.TargetSchemaSHA256)) {
		return a, st, errors.New("rebaseline_anchor_invalid_fields: workspace/sourceNode/graphId/workspaceRecovery* fail the loader rules")
	}
	return a, st, nil
}

// writeRootFile atomically replaces path with raw, mode 0600, keeping owner.
func writeRootFile(path string, raw []byte, uid, gid uint32, chown bool) error {
	dir := filepath.Dir(path)
	f, e := os.CreateTemp(dir, "."+filepath.Base(path)+".pending-")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	e = f.Chmod(0o600)
	if e == nil && chown {
		e = f.Chown(int(uid), int(gid))
	}
	if e == nil {
		_, e = f.Write(raw)
	}
	if e == nil {
		e = f.Sync()
	}
	if c := f.Close(); e == nil {
		e = c
	}
	if e == nil {
		e = os.Rename(tmp, path)
	}
	if e != nil {
		return e
	}
	d, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

// auto: control_plane rebaseline-auto enable|disable [-dry-run]
func (c *rebaselineCLI) auto(args []string) error {
	if len(args) < 1 || (args[0] != "enable" && args[0] != "disable") {
		return errors.New("usage: control_plane rebaseline-auto enable|disable [-dry-run]")
	}
	f := flag.NewFlagSet("rebaseline-auto", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dry := f.Bool("dry-run", false, "print the new anchor, write nothing")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return errors.New("rebaseline_auto_invalid_options: only -dry-run is accepted")
	}
	if !c.isRoot() {
		return errors.New("rebaseline_auto_requires_root: the anchor is root-owned; run as root")
	}
	a, st, e := c.readAnchor()
	if e != nil {
		return e
	}
	want := args[0] == "enable"
	if a.AutoRebaseline == want {
		fmt.Fprintf(c.out, "autoRebaseline already %t in %s; nothing written.\n", want, c.anchorPath)
		return nil
	}
	a.AutoRebaseline = want
	raw, e := jsonMarshalCanonicalAnchor(a)
	if e != nil {
		return e
	}
	if *dry {
		fmt.Fprintf(c.out, "%s\n(dry-run: would write %s, mode 0600, owner %d:%d)\n", raw, c.anchorPath, st.Uid, st.Gid)
		return nil
	}
	if e = writeRootFile(c.anchorPath, raw, st.Uid, st.Gid, true); e != nil {
		return fmt.Errorf("rebaseline_auto_write_failed: %v", e)
	}
	if _, _, e = c.readAnchor(); e != nil {
		return fmt.Errorf("rebaseline_auto_verify_failed: %v", e)
	}
	if want {
		fmt.Fprintf(c.out, "autoRebaseline=true written to %s. Needs REBASELINE_AUTO_APPROVE=true on the Security and signer Workers; the supervisor reads the anchor on its next tick (no restart needed).\n", c.anchorPath)
	} else {
		fmt.Fprintf(c.out, "autoRebaseline removed from %s (manual owner approval and bounded retries again).\n", c.anchorPath)
	}
	return nil
}

// The loader accepts only bytes equal to json.Marshal of the decoded struct.
func jsonMarshalCanonicalAnchor(a rebaselineSourceAnchor) ([]byte, error) {
	raw, e := json.Marshal(a)
	var back rebaselineSourceAnchor
	if e != nil || !decodeCanonicalBaseline(raw, &back) {
		return nil, errors.New("rebaseline_anchor_encode_failed: re-encoded anchor is not canonical")
	}
	return raw, nil
}
