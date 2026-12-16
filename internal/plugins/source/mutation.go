package source

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

type mutationLock struct {
	init sync.Once
	gate chan struct{}
}

type mutationContextKey struct{}

type mutationLease struct {
	manager *Manager
	active  atomic.Bool
}

// LockMutation serializes plugin disk and install-state changes on this server.
// Pass the returned context only to operations called synchronously under the
// lock, then defer release. Nested source operations reuse the same lease.
func (m *Manager) LockMutation(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if lease, ok := ctx.Value(mutationContextKey{}).(*mutationLease); ok && lease.manager == m && lease.active.Load() {
		return ctx, func() {}, nil
	}
	m.mutations.init.Do(func() { m.mutations.gate = make(chan struct{}, 1) })
	select {
	case m.mutations.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx, nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-m.mutations.gate
		return ctx, nil, err
	}
	lease := &mutationLease{manager: m}
	lease.active.Store(true)
	return context.WithValue(ctx, mutationContextKey{}, lease), func() {
		lease.active.Store(false)
		<-m.mutations.gate
	}, nil
}

// checkInstallKind protects the key-only state row and prevents an install
// from keeping two artifacts of the same key in different kind directories.
func (m *Manager) checkInstallKind(entry *Entry) (string, error) {
	current := m.installedVersions()[entry.Key]
	if current[0] == "" {
		return "", nil
	}
	if entry.Kind == "" {
		entry.Kind = current[0]
	}
	if current[0] != wickplugin.NormalizeKind(entry.Kind) {
		return "", fmt.Errorf("another plugin kind already uses key %q", entry.Key)
	}
	return current[1], nil
}
