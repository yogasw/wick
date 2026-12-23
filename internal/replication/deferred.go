package replication

import (
	"context"
	"sync"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

// DeferredMetadataService is installed only by explicit core trust-path
// configuration. If owner approval has not yet arrived, every call denies.
// The first request after the approved installer completes activates the
// exact pinned resolver without a core restart or permission change.
type DeferredMetadataService struct {
	TrustPath  string
	Connectors *connectors.Service
	Configs    *configs.Service
	mu         sync.Mutex
	service    *MetadataService
}

func (d *DeferredMetadataService) get(ctx context.Context) (*MetadataService, error) {
	if d == nil || d.TrustPath == "" || d.Connectors == nil || d.Configs == nil {
		return nil, ErrDenied
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.service != nil {
		return d.service, nil
	}
	r, e := LoadCoreResolver(d.TrustPath)
	if e != nil {
		return nil, ErrDenied
	}
	if e = d.Configs.PrepareReplicaUI(ctx, func(context.Context) error { return nil }); e != nil {
		return nil, ErrDenied
	}
	d.service = &MetadataService{Connectors: d.Connectors, Configs: d.Configs, Resolve: r}
	return d.service, nil
}
func (d *DeferredMetadataService) Capture(ctx context.Context, q replica.CaptureRequest) (replica.CaptureResult, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.CaptureResult{}, e
	}
	return s.Capture(ctx, q)
}
func (d *DeferredMetadataService) Apply(ctx context.Context, q replica.ApplyRequest) (replica.ApplyResult, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.ApplyResult{}, e
	}
	return s.Apply(ctx, q)
}
func (d *DeferredMetadataService) PrepareCommitment(ctx context.Context, q replica.LogicalDelivery) (replica.MappingAttestation, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.MappingAttestation{}, e
	}
	return s.PrepareCommitment(ctx, q)
}
