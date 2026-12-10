package custom

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/tool"
)

// ownerTagRecorder is a TagEnsurer that remembers which owner tags were linked.
type ownerTagRecorder struct {
	owners map[string]string // instance id -> user id
}

func (r *ownerTagRecorder) EnsureToolDefaultTags(context.Context, string, []tool.DefaultTag) error {
	return nil
}

func (r *ownerTagRecorder) CreateOwnerTag(_ context.Context, connectorID, userID string) error {
	if r.owners == nil {
		r.owners = map[string]string{}
	}
	r.owners[connectorID] = userID
	return nil
}

// saveNewSeq keeps draft keys unique: SaveNew registers its module in the
// process-wide registry, so a repeated run (-count) must not reuse a key.
var saveNewSeq atomic.Int64

func uniqueKey(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, saveNewSeq.Add(1))
}

// newSaveNewService wires a custom Service over a real connectors service,
// because SaveNew seeds rows and links tags through it.
func newSaveNewService(t *testing.T) (*Service, *connectors.Service, *ownerTagRecorder) {
	t.Helper()
	db := newTestDB(t)
	cfgs := configs.NewService(db)
	if err := cfgs.Bootstrap(context.Background()); err != nil {
		t.Fatalf("configs bootstrap: %v", err)
	}
	connSvc := connectors.NewServiceFromDB(db)
	connSvc.SetConfigs(cfgs)
	svc := New(Deps{DB: db, Connectors: connSvc, Keys: cfgs})
	rec := &ownerTagRecorder{}
	svc.SetTags(rec)
	return svc, connSvc, rec
}

// A single-instance definition seeds its own row. That row must belong to the
// person who created the definition; a system-owned row with no owner tag is
// invisible to its author.
func TestSaveNewSingleInstanceRowBelongsToCreator(t *testing.T) {
	ctx := context.Background()
	svc, connSvc, rec := newSaveNewService(t)

	d := validDraft()
	d.Key = uniqueKey("adopt_seed_single")
	d.Name = "Adopt Seed Single"
	d.Single = true

	_, instanceID, err := svc.SaveNew(ctx, d, "user-creator")
	if err != nil {
		t.Fatalf("SaveNew: %v", err)
	}
	if instanceID == "" {
		t.Fatal("single-instance def should seed its row")
	}

	row, err := connSvc.Get(ctx, instanceID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if row.CreatedBy != "user-creator" {
		t.Errorf("seeded row CreatedBy = %q, want the creator", row.CreatedBy)
	}
	if rec.owners[instanceID] != "user-creator" {
		t.Errorf("owner tag on seeded row = %q, want the creator", rec.owners[instanceID])
	}
}

// A multi-instance definition seeds no row, so there is nothing to hand over.
func TestSaveNewMultiInstanceSeedsNoRow(t *testing.T) {
	ctx := context.Background()
	svc, _, rec := newSaveNewService(t)

	d := validDraft()
	d.Key = uniqueKey("adopt_seed_multi")
	d.Name = "Adopt Seed Multi"

	_, instanceID, err := svc.SaveNew(ctx, d, "user-creator")
	if err != nil {
		t.Fatalf("SaveNew: %v", err)
	}
	if instanceID != "" || len(rec.owners) != 0 {
		t.Errorf("multi-instance def seeded a row (%q) or tagged an owner (%v)", instanceID, rec.owners)
	}
}
