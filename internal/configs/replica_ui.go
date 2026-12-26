package configs

import (
	"context"
	"errors"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

var ErrReplicaUI = errors.New("shared UI setting replica application denied or conflicted")
var replicaID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
var revisionDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// ReplicaUIRequest is deliberately limited to the one non-security config
// groups collapse preference. A trusted core caller validates the incoming
// signed receipt, current exact workspace/record permission and resolved
// conflict before passing it here; arbitrary config names are not accepted.
type ReplicaUIRequest struct {
	Workspace, SourceNode, Revision, PreviousRevision string
	Expected, Desired                                 bool
}
type ReplicaUIAuthorizer func(context.Context, ReplicaUIRequest) error

type replicaUIState struct {
	Workspace string `gorm:"primaryKey;type:varchar(128)"`
	Revision  string `gorm:"type:varchar(64)"`
}

func (replicaUIState) TableName() string { return "wick_replica_ui_state" }

type replicaUIReceipt struct {
	Workspace         string `gorm:"primaryKey;type:varchar(128)"`
	Revision          string `gorm:"primaryKey;type:varchar(64)"`
	SourceNode        string
	PreviousRevision  string
	Expected, Desired bool
}

func (replicaUIReceipt) TableName() string { return "wick_replica_ui_receipts" }

func (s *Service) lockReplicaUI(owner, key string) func() {
	var lock *sync.Mutex
	if strings.HasPrefix(owner, "connector:") {
		lock = &s.replicaConnectorWrite
	} else if owner == "" && key == KeyConfigGroupsCollapsed {
		lock = &s.replicaUIWrite
	} else {
		return func() {}
	}
	lock.Lock()
	done := false
	return func() {
		if !done {
			done = true
			lock.Unlock()
		}
	}
}

// PrepareReplicaUI must be explicitly called by a reviewed, authorized core
// integration. Merely booting Wick or installing a plugin does not create
// replication state tables or activate a replication capability.
func (s *Service) PrepareReplicaUI(ctx context.Context, authorize func(context.Context) error) error {
	if s == nil || s.repo == nil || authorize == nil || authorize(ctx) != nil {
		return ErrReplicaUI
	}
	unlock := s.lockReplicaUI("", KeyConfigGroupsCollapsed)
	defer unlock()
	return s.repo.db.WithContext(ctx).AutoMigrate(&replicaUIState{}, &replicaUIReceipt{})
}
func validReplicaUI(r ReplicaUIRequest) bool {
	return replicaID.MatchString(r.Workspace) && replicaID.MatchString(r.SourceNode) && revisionDigest.MatchString(r.Revision) && (r.PreviousRevision == "" || revisionDigest.MatchString(r.PreviousRevision)) && r.Revision != r.PreviousRevision
}

// ApplyReplicaUI applies only a compare-and-set of the approved bool setting.
// Receipt insertion, current revision and value update are one transaction;
// old deliveries never overwrite a later local edit. The grant callback must
// be a local authoritative cached-policy/receipt verification, not network IO.
// No REST or plugin route is exported here.
func (s *Service) ApplyReplicaUI(ctx context.Context, r ReplicaUIRequest, authorize ReplicaUIAuthorizer) error {
	if s == nil || s.repo == nil || !validReplicaUI(r) || authorize == nil || authorize(ctx, r) != nil {
		return ErrReplicaUI
	}
	unlock := s.lockReplicaUI("", KeyConfigGroupsCollapsed)
	defer unlock()
	before, after := strconv.FormatBool(r.Expected), strconv.FormatBool(r.Desired)
	if _, _, set := EnvOverrideFor(KeyConfigGroupsCollapsed); set {
		return ErrReplicaUI
	}
	if s.validate("", KeyConfigGroupsCollapsed, after) != nil {
		return ErrReplicaUI
	}
	key := ownerKey{Owner: "", Key: KeyConfigGroupsCollapsed}
	s.mu.RLock()
	meta, ok := s.meta[key]
	s.mu.RUnlock()
	if !ok || meta.Type != "bool" || meta.IsSecret || meta.Locked || meta.CanRegenerate || meta.Required {
		return ErrReplicaUI
	}
	var fresh entity.Config
	var applied bool
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if authorize(ctx, r) != nil {
			return ErrReplicaUI
		}
		want := replicaUIReceipt{Workspace: r.Workspace, Revision: r.Revision, SourceNode: r.SourceNode, PreviousRevision: r.PreviousRevision, Expected: r.Expected, Desired: r.Desired}
		var prior replicaUIReceipt
		e := tx.Where("workspace=? AND revision=?", r.Workspace, r.Revision).First(&prior).Error
		if e == nil {
			if prior != want {
				return ErrReplicaUI
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		var other int64
		if err := tx.Model(&replicaUIState{}).Where("workspace <> ?", r.Workspace).Count(&other).Error; err != nil || other > 0 {
			return ErrReplicaUI
		}
		var state replicaUIState
		e = tx.Where("workspace=?", r.Workspace).First(&state).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			if r.PreviousRevision != "" {
				return ErrReplicaUI
			}
		} else if e != nil {
			return e
		} else if state.Revision != r.PreviousRevision {
			return ErrReplicaUI
		}
		if e = tx.Where("owner=? AND key=?", "", KeyConfigGroupsCollapsed).First(&fresh).Error; e != nil {
			return e
		}
		if fresh.Type != "bool" || fresh.IsSecret || fresh.Locked || fresh.CanRegenerate || fresh.Required || fresh.Value != before {
			return ErrReplicaUI
		}
		if before != after {
			result := tx.Model(&entity.Config{}).Where("owner=? AND key=? AND value=? AND type=? AND is_secret=? AND locked=? AND can_regenerate=? AND required=?", "", KeyConfigGroupsCollapsed, before, "bool", false, false, false, false).Update("value", after)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrReplicaUI
			}
		}
		if state.Workspace == "" {
			if err := tx.Create(&replicaUIState{Workspace: r.Workspace, Revision: r.Revision}).Error; err != nil {
				return err
			}
		} else {
			change := tx.Model(&replicaUIState{}).Where("workspace=? AND revision=?", r.Workspace, r.PreviousRevision).Update("revision", r.Revision)
			if change.Error != nil {
				return change.Error
			}
			if change.RowsAffected != 1 {
				return ErrReplicaUI
			}
		}
		if err := tx.Create(&want).Error; err != nil {
			return err
		}
		if err := tx.Where("owner=? AND key=?", "", KeyConfigGroupsCollapsed).First(&fresh).Error; err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	if !applied {
		return nil
	}
	s.dropSnapshot("", KeyConfigGroupsCollapsed)
	s.mu.Lock()
	s.cache[key] = fresh
	hook := s.onChange
	s.mu.Unlock()
	unlock()
	if hook != nil && before != after {
		hook(ctx, "", KeyConfigGroupsCollapsed, before, after)
	}
	return nil
}

// CaptureReplicaUI returns the current value of the explicitly allowlisted
// non-secret UI setting only. The policy callback verifies the recipient scope.
func (s *Service) CaptureReplicaUI(ctx context.Context, authorize func(context.Context) error) (bool, error) {
	if s == nil || authorize == nil || authorize(ctx) != nil {
		return false, ErrReplicaUI
	}
	unlock := s.lockReplicaUI("", KeyConfigGroupsCollapsed)
	defer unlock()
	row, err := s.repo.FindByOwnerKey(ctx, "", KeyConfigGroupsCollapsed)
	if err != nil || row.Type != "bool" || row.IsSecret || row.Locked || row.CanRegenerate || row.Required || (row.Value != "true" && row.Value != "false") {
		return false, ErrReplicaUI
	}
	return row.Value == "true", nil
}
