// Package keyprovider separates operational key selection from Wick's record
// formats. The capability probe does not confer unlock authority.
package keyprovider

import (
	"context"
	"errors"
	"fmt"

	"github.com/yogasw/wick/internal/pqwrap"
)

type Store string

const (
	Core     Store = "core"
	Exchange Store = "secure_exchange"
)

var ErrRemoteLocked = errors.New("remote key provider is locked: no verified remote unwrap bridge")

type Capabilities struct {
	Version       int  `json:"version"`
	ApprovalState bool `json:"approval_state"`
	RemoteUnlock  bool `json:"remote_unlock"`
	HybridHPKE    bool `json:"hybrid_hpke"`
}

// Provider yields an in-process Protector rather than exposing key bytes.
// Choosing a failing provider never falls back to another provider.
type Provider interface {
	Probe(context.Context) (Capabilities, error)
	Unlock(context.Context, Store) (pqwrap.Protector, error)
}

type Files struct {
	Private               string
	Bundle                string
	SharedExchangeContext bool
}

type Local struct {
	Core     Files
	Exchange Files
}

func (l Local) Probe(ctx context.Context) (Capabilities, error) {
	if _, err := l.Unlock(ctx, Core); err != nil {
		return Capabilities{}, err
	}
	return Capabilities{Version: 1, HybridHPKE: true}, nil
}

func (l Local) Unlock(ctx context.Context, store Store) (pqwrap.Protector, error) {
	if err := ctx.Err(); err != nil {
		return pqwrap.Protector{}, err
	}
	var files Files
	switch store {
	case Core:
		files = l.Core
		if files.SharedExchangeContext {
			return pqwrap.Protector{}, errors.New("Core requires the Core bundle context")
		}
	case Exchange:
		files = l.Exchange
	default:
		return pqwrap.Protector{}, fmt.Errorf("unsupported key store %q", store)
	}
	if files.SharedExchangeContext {
		return pqwrap.FromExchangeBundle(files.Private, files.Bundle)
	}
	return pqwrap.FromFiles(files.Private, files.Bundle)
}

var _ Provider = Local{}
