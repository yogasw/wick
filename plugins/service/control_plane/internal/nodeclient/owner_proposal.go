package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"math/big"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/commandintent"
)

// PrivateProposalLookup must access the trusted current proposal store. It
// cannot read from an owner's HTTP body or use a device bearer credential.
type PrivateProposalLookup func(ctx context.Context, workspace, node, id string) (Command, error)

// OwnerNodePolicy verifies current owner eligibility for this exact verified
// proposal. It must not authorize on owner display names or request headers.
type OwnerNodePolicy func(context.Context, commandintent.Owner, commandintent.Action) error

// NewOwnerProposalResolver pins the mailbox and target node before serving
// any owner approval. It does not grant owner read access to the device
// mailbox; the private proposal lookup and owner policy must be provisioned.
func NewOwnerProposalResolver(mailbox *ecdsa.PublicKey, workspace, node string, lookup PrivateProposalLookup, policy OwnerNodePolicy) (commandintent.OwnerActionResolver, error) {
	if _, e := publicJWK(mailbox); e != nil || !idPattern.MatchString(workspace) || !idPattern.MatchString(node) || lookup == nil || policy == nil {
		return nil, errCommand
	}
	pin := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).Set(mailbox.X), Y: new(big.Int).Set(mailbox.Y)}
	return func(ctx context.Context, owner commandintent.Owner, id string) (commandintent.Action, error) {
		if ctx.Err() != nil || !idPattern.MatchString(id) || owner.Account == "" || owner.Subject == "" {
			return commandintent.Action{}, errCommand
		}
		raw, e := lookup(ctx, workspace, node, id)
		if e != nil {
			return commandintent.Action{}, errCommand
		}
		cmd := copyDispatchCommand(raw)
		if cmd.ID != id || !verifyCommand(pin, cmd, workspace, node, time.Now().UnixMilli()) {
			return commandintent.Action{}, errCommand
		}
		action := commandAction(cmd)
		if policy(ctx, owner, action) != nil || ctx.Err() != nil || !verifyCommand(pin, cmd, workspace, node, time.Now().UnixMilli()) {
			return commandintent.Action{}, errCommand
		}
		return action, nil
	}, nil
}
