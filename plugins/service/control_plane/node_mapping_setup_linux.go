//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	wickhost "github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
)

const cfgMappingSetup = "logical_mapping_setup_profile"

type mappingSetupProfile struct {
	Trust      string `json:"trust"`
	Draft      string `json:"draft"`
	Proposal   string `json:"proposal"`
	Approval   string `json:"approval"`
	CoreBinary string `json:"coreBinary"`
	CoreSHA256 string `json:"coreSHA256"`
}

var errMappingSetup = errors.New("logical mapping setup unavailable")

const automaticMappingProfile = "automatic-core-catalog"

func automaticProfile() string {
	home, e := os.UserHomeDir()
	if e != nil {
		return ""
	}
	if canonicalNodePath(replica.ConfiguredTrustFile(home)) {
		return automaticMappingProfile
	}
	return ""
}
func readMappingSetup(path string) (mappingSetupProfile, error) {
	var p mappingSetupProfile
	if path == automaticMappingProfile {
		home, e := os.UserHomeDir()
		if e != nil {
			return p, errMappingSetup
		}
		p.Trust = replica.ConfiguredTrustFile(home)
		if !canonicalNodePath(p.Trust) {
			return p, errMappingSetup
		}
		raw, e := nodeRead(p.Trust, 16384)
		if e != nil {
			return p, errMappingSetup
		}
		var f struct {
			PermitDirectory string `json:"permitDirectory"`
		}
		if json.Unmarshal(raw, &f) != nil || !canonicalNodePath(f.PermitDirectory) {
			return p, errMappingSetup
		}
		p.Draft = filepath.Join(f.PermitDirectory, "automatic-draft.json")
		p.Proposal = filepath.Join(f.PermitDirectory, "automatic-proposal.json")
		p.Approval = filepath.Join(f.PermitDirectory, "automatic-approval.json")
		return p, nil
	}
	if !canonicalNodePath(path) {
		return p, errMappingSetup
	}
	raw, e := nodeRead(path, 16384)
	if e != nil {
		return p, errMappingSetup
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil {
		return p, errMappingSetup
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return p, errMappingSetup
	}
	seen := map[string]bool{path: true}
	for _, x := range []string{p.Trust, p.Draft, p.Proposal, p.Approval, p.CoreBinary} {
		valid := canonicalNodePath(x)
		if x == p.Proposal || x == p.Approval {
			valid = valid || absent(x) && filepath.IsAbs(x) && filepath.Clean(x) == x && canonicalNodePath(filepath.Dir(x))
		}
		if !valid || seen[x] {
			return p, errMappingSetup
		}
		seen[x] = true
	}
	if !replica.Digest(p.CoreSHA256) {
		return p, errMappingSetup
	}
	return p, nil
}
func verifiedCoreHook(ctx context.Context, p mappingSetupProfile, complete bool) error {
	if ctx.Err() != nil {
		return errMappingSetup
	}
	fd, e := unix.Open(p.CoreBinary, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if e != nil {
		return errMappingSetup
	}
	f := os.NewFile(uintptr(fd), p.CoreBinary)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) || st.Mode&0022 != 0 || st.Size < 1 || st.Size > 512<<20 || st.Mode&0111 == 0 {
		return errMappingSetup
	}
	h := sha256.New()
	if n, e := io.Copy(h, io.LimitReader(f, 512<<20+1)); e != nil || n != st.Size || hex.EncodeToString(h.Sum(nil)) != p.CoreSHA256 {
		return errMappingSetup
	}
	// Execute exact verified descriptor, not a replaceable path.
	action := "control-plane-prepare-replica"
	flag := "--proposal"
	arg := p.Proposal
	if complete {
		action = "control-plane-complete-replica"
		flag = "--approval"
		arg = p.Approval
	}
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "plugin", action, "--trust-file", p.Trust, "--draft", p.Draft, flag, arg)
	cmd.ExtraFiles = []*os.File{f}
	home, e := os.UserHomeDir()
	if e != nil || !canonicalNodePath(home) {
		return errMappingSetup
	}
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if e = cmd.Run(); e != nil {
		return errMappingSetup
	}
	return nil
}
func readPublicMappingProposal(path string) (replica.MappingOwnerProposal, error) {
	var p replica.MappingOwnerProposal
	raw, e := nodeRead(path, 65536)
	if e != nil {
		return p, e
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil {
		return p, errMappingSetup
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return p, errMappingSetup
	}
	canon, e := json.Marshal(p)
	if e != nil || !bytes.Equal(canon, raw) {
		return p, errMappingSetup
	}
	return p, nil
}
func writeApprovedMapping(path string, a replica.SignedMappingApproval) error {
	raw, e := json.Marshal(a)
	if e != nil || len(raw) > 65536 {
		return errMappingSetup
	}
	if old, e := nodeRead(path, 65536); e == nil {
		if bytes.Equal(old, raw) {
			return nil
		}
		return errMappingSetup
	} else if !errors.Is(e, os.ErrNotExist) {
		return errMappingSetup
	}
	parent := filepath.Dir(path)
	dir, e := openNodeStateDirectory(parent)
	if e != nil {
		return errMappingSetup
	}
	defer dir.Close()
	name := filepath.Base(path)
	if name == "." || strings.Contains(name, "/") {
		return errMappingSetup
	}
	tmp, e := os.CreateTemp(parent, ".mapping-approved-")
	if e != nil {
		return errMappingSetup
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if tmp.Chmod(0600) != nil {
		return errMappingSetup
	}
	if n, e := tmp.Write(raw); e != nil || n != len(raw) || tmp.Sync() != nil || tmp.Close() != nil {
		return errMappingSetup
	}
	if os.Link(tmp.Name(), path) != nil {
		return errMappingSetup
	}
	return dir.Sync()
}

// Called by the existing service-owned periodic controller, not a new
// standalone daemon. Node lock and durable sequence are shared with pairing,
// heartbeat and backup. It sends only the core-generated public commitment.
func (c *pairingController) mappingSetupTick(ctx context.Context, profile string) (string, error) {
	p, e := readMappingSetup(profile)
	if e != nil {
		return "Setup profile unavailable", e
	}
	if profile != automaticMappingProfile {
		if _, e = readPublicMappingProposal(p.Proposal); e != nil {
			if !errors.Is(e, os.ErrNotExist) {
				return "Public commitment unavailable", errMappingSetup
			}
			if e = verifiedCoreHook(ctx, p, false); e != nil {
				return "Core setup unavailable", e
			}
		}
	}
	state, credential, _ := c.pairPaths()
	dir, lock, e := nodeState(state)
	if e != nil {
		return "Waiting for protected device", e
	}
	defer dir.Close()
	defer lock.Close()
	keys, e := nodeKeys(credential, state)
	if e != nil {
		return "Device credentials unavailable", e
	}
	defer keys.clear()
	meta, device, e := loadNode(state, keys)
	if e != nil {
		return "Pair device first", e
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		return "Gate connection unavailable", e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(state, sessionFile), &enrolled) != nil {
		return "Pair device first", errMappingSetup
	}
	transition := c.successorJoinFence()
	var selectedTrust r2JoinTrust
	if transition {
		fp, e := nodeclient.Fingerprint(&device.PublicKey)
		ss := pairingStatus{State: state, Credential: credential, Origin: meta.Origin, Workspace: meta.Workspace, NodeID: enrolled.NodeID, Fingerprint: fp, Enrolled: true}
		if e != nil || profile != automaticMappingProfile || !c.successorReplicaSelected(ss) {
			return "Select protected epoch 2 mapping trust", errSuccessorReplicaSelection
		}
		selectedTrust, _, e = readR2JoinTrust()
		if e == nil && selectedTrust.SameNodeValidationOnly {
			return "Same-node validation trust is not a Join mapping trust", errJoinR2Native
		}
		if e != nil {
			return "Successor mapping trust unavailable", e
		}
	}

	db, seq, e := nodeSequences(ctx, state, false)
	if e != nil {
		return "Device sequence unavailable", e
	}
	defer db.Close()
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if e != nil {
		return "Device enrollment unavailable", e
	}
	proposal, e := readPublicMappingProposal(p.Proposal)
	if profile == automaticMappingProfile && errors.Is(e, os.ErrNotExist) {
		host, err := wickhost.FromEnv()
		if err != nil {
			return "Core setup permission unavailable", err
		}
		bridge := nodeclient.ReplicaHost{Host: host}
		catalog, err := bridge.ConnectorCatalog(ctx)
		if err != nil {
			return "Owner connector catalog unavailable", err
		}
		if transition && (catalog.Epoch != successorReplicaEpoch || catalog.Workspace != selectedTrust.Workspace || catalog.Graph != selectedTrust.Graph || catalog.Node != selectedTrust.Node) {
			return "Core still using old mapping trust; controlled reload required", errSuccessorReplicaSelection
		}
		if err = session.SubmitConnectorCatalog(ctx, catalog); err != nil {
			return "Waiting for verified join pair", err
		}
		union, ready, err := session.ReadConnectorUnion(ctx, catalog)
		if err != nil {
			return "Waiting for connector catalog", err
		}
		if !ready {
			return "Waiting for other device catalog", nil
		}
		proposal, e = bridge.ConnectorDraft(ctx, replica.ConnectorDraftRequest{Catalog: catalog, Union: union})
	}
	if e != nil {
		return "Core mapping commitment unavailable", e
	}
	if transition && (proposal.Approval.Epoch != successorReplicaEpoch ||
		proposal.Approval.Workspace != selectedTrust.Workspace || proposal.Approval.Graph != selectedTrust.Graph ||
		proposal.Approval.Node != selectedTrust.Node || proposal.Approval.RecoveryFingerprint != selectedTrust.RecoveryFingerprint) {
		return "Old mapping proposal fenced", errSuccessorReplicaSelection
	}
	status, e := session.ProposeMapping(ctx, proposal)
	if e != nil {
		return "Waiting for Gate setup", e
	}
	if status == "awaiting-owner" {
		return "Waiting for Gate owner approval", nil
	}
	// A lost response is retried using exact public policy commitment. No key
	// regeneration, overwrite, or new owner approval on restart.
	approval, e := session.ReadMappingApproval(ctx, proposal)
	if e != nil {
		return "Waiting for signed approval", e
	}
	if profile == automaticMappingProfile {
		host, err := wickhost.FromEnv()
		if err != nil {
			return "Core setup permission unavailable", err
		}
		if err = (nodeclient.ReplicaHost{Host: host}).FinishConnectorDraft(ctx, approval); err != nil {
			return "Core approval verification unavailable", err
		}
		return "Owner mapping installed", nil
	}
	if e = writeApprovedMapping(p.Approval, approval); e != nil {
		return "Approval differs from local setup", e
	}
	if e = verifiedCoreHook(ctx, p, true); e != nil {
		return "Core approval verification unavailable", e
	}
	return "Owner mapping installed", nil
}
