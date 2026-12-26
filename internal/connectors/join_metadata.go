package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
)

var (
	ErrJoinDenied   = errors.New("connector metadata join denied")
	ErrJoinConflict = errors.New("connector metadata join conflict")
)

// JoinConnectorIdentity is an explicit trusted mapping, never inferred by
// matching label, kind, or IDs across databases. Owner is the local principal.
type JoinConnectorIdentity struct {
	Workspace string
	StableID  string
	LocalID   string
	Kind      string
	Owner     string
}

// ConnectorJoinProjection intentionally contains no local UUID, principal,
// disabled/ACL flags, descriptions, config values or account details.
type ConnectorJoinProjection struct {
	StableID string
	Kind     string
	Label    string
}

// ConnectorJoinCaptureGrant must validate current source authorization for
// the exact workspace, stable ID, owner, kind and local ID. No public endpoint
// may supply an implementation. Nil is denied.
type ConnectorJoinCaptureGrant func(context.Context, JoinConnectorIdentity) error

// ConnectorJoinApplyRequest is the exact local mutation a trusted receipt
// verifier approves. A nil ExpectedLabel explicitly means create a new
// disabled row; a nonnil ExpectedLabel means compare-and-swap an existing row.
type ConnectorJoinApplyRequest struct {
	Identity      JoinConnectorIdentity
	ExpectedLabel *string
	Label         string
	Receipt       string
}

// ConnectorJoinReceiptGrant must verify the encrypted logical revision and
// receipt, source/recipient membership, scope, current grant/revocation, and
// expected local mapping/label. A caller-supplied remote boolean is NOT a
// verifier. This API is internal only; runtime binding is intentionally absent.
type ConnectorJoinReceiptGrant func(context.Context, ConnectorJoinApplyRequest) error

type ConnectorJoinAck struct {
	Receipt        string
	LocalID        string
	AlreadyApplied bool
}

func joinID(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}
func joinUUID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u != uuid.Nil && u.String() == s
}
func joinLabel(s string) bool {
	if len(s) == 0 || len(s) > 255 || strings.TrimSpace(s) != s || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func joinIdentityValid(i JoinConnectorIdentity) bool {
	return joinID(i.Workspace, 128) && joinID(i.StableID, 128) && joinUUID(i.LocalID) && joinID(i.Kind, 100) && joinUUID(i.Owner)
}
func joinReceiptValid(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// CaptureJoinMetadata uses a narrow repo query after checking the source
// grant. Identity and owner are compared exactly; no account/config reads.
func (s *Service) CaptureJoinMetadata(ctx context.Context, i JoinConnectorIdentity, authorize ConnectorJoinCaptureGrant) (ConnectorJoinProjection, error) {
	if !joinIdentityValid(i) || authorize == nil || authorize(ctx, i) != nil || ctx.Err() != nil {
		return ConnectorJoinProjection{}, ErrJoinDenied
	}
	return s.repo.captureJoinMetadata(ctx, i)
}

func (r *Repo) captureJoinMetadata(ctx context.Context, i JoinConnectorIdentity) (ConnectorJoinProjection, error) {
	var mapping entity.ConnectorJoinMapping
	err := r.db.WithContext(ctx).Where("(workspace = ? AND stable_id = ?) OR local_id = ?", i.Workspace, i.StableID, i.LocalID).Take(&mapping).Error
	if err == nil {
		if mapping.Workspace != i.Workspace || mapping.StableID != i.StableID || mapping.LocalID != i.LocalID || mapping.Kind != i.Kind {
			return ConnectorJoinProjection{}, ErrJoinConflict
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return ConnectorJoinProjection{}, ErrJoinConflict
	}
	var c entity.Connector
	if err := r.db.WithContext(ctx).Select("id", "key", "label", "created_by").Where("id = ?", i.LocalID).Take(&c).Error; err != nil || c.ID != i.LocalID || c.Key != i.Kind || c.CreatedBy != i.Owner || !joinLabel(c.Label) {
		return ConnectorJoinProjection{}, ErrJoinConflict
	}
	return ConnectorJoinProjection{i.StableID, c.Key, c.Label}, nil
}

// ApplyJoinMetadata applies precisely one reviewed metadata revision. A grant
// is required on every invocation including retry. No credential, ACL, session,
// config or enable state is copied. New rows remain disabled and have no
// imported configs; ordinary local config reconciliation is separate.
func (s *Service) ApplyJoinMetadata(ctx context.Context, req ConnectorJoinApplyRequest, authorize ConnectorJoinReceiptGrant) (ConnectorJoinAck, error) {
	if req.ExpectedLabel != nil { // copy mutable caller pointer before authorization
		v := *req.ExpectedLabel
		req.ExpectedLabel = &v
	}
	if !joinIdentityValid(req.Identity) || !joinLabel(req.Label) || !joinReceiptValid(req.Receipt) || (req.ExpectedLabel != nil && !joinLabel(*req.ExpectedLabel)) || authorize == nil {
		return ConnectorJoinAck{}, ErrJoinDenied
	}
	// Pass a separate pointer so the verifier cannot mutate the operation.
	check := req
	if req.ExpectedLabel != nil {
		v := *req.ExpectedLabel
		check.ExpectedLabel = &v
	}
	if authorize(ctx, check) != nil || ctx.Err() != nil {
		return ConnectorJoinAck{}, ErrJoinDenied
	}
	mod, ok := s.Module(req.Identity.Kind)
	if !ok || (req.ExpectedLabel == nil && mod.Meta.Fixed) {
		return ConnectorJoinAck{}, ErrJoinDenied
	}
	raw, _ := json.Marshal(req)
	sum := sha256.Sum256(raw)
	return s.repo.applyJoinMetadata(ctx, req, hex.EncodeToString(sum[:]))
}

func (r *Repo) applyJoinMetadata(ctx context.Context, req ConnectorJoinApplyRequest, fingerprint string) (ConnectorJoinAck, error) {
	i := req.Identity
	ack := ConnectorJoinAck{Receipt: req.Receipt, LocalID: i.LocalID}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var old entity.ConnectorJoinReceipt
		e := tx.Where("receipt = ?", req.Receipt).Take(&old).Error
		if e == nil {
			if old.Receipt != req.Receipt || old.RequestDigest != fingerprint || old.LocalID != i.LocalID {
				return ErrJoinConflict
			}
			ack.AlreadyApplied = true
			return nil // durable acknowledgement of prior operation, never reapplies
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		var mapping entity.ConnectorJoinMapping
		e = tx.Where("workspace = ? AND stable_id = ?", i.Workspace, i.StableID).Take(&mapping).Error
		if e == nil {
			if mapping.Workspace != i.Workspace || mapping.StableID != i.StableID || mapping.LocalID != i.LocalID || mapping.Kind != i.Kind || req.ExpectedLabel == nil {
				return ErrJoinConflict
			}
		} else if errors.Is(e, gorm.ErrRecordNotFound) {
			mapping = entity.ConnectorJoinMapping{Workspace: i.Workspace, StableID: i.StableID, LocalID: i.LocalID, Kind: i.Kind}
			if e = tx.Create(&mapping).Error; e != nil {
				return e
			} // unique local ID across scopes
		} else {
			return e
		}

		var row entity.Connector
		e = tx.Where("id = ?", i.LocalID).Take(&row).Error
		if req.ExpectedLabel == nil {
			if !errors.Is(e, gorm.ErrRecordNotFound) {
				return ErrJoinConflict
			}
			// Require an existing approved local admin/owner: never import identities.
			var user entity.User
			if e = tx.Select("id", "approved", "role", "is_owner").Where("id = ?", i.Owner).Take(&user).Error; e != nil || user.ID != i.Owner || !user.Approved || !user.IsAdmin() {
				return ErrJoinDenied
			}
			// A caller must choose a fresh local UUID; orphaned credential/config,
			// account and tag rows must never attach to the newly imported metadata.
			for _, probe := range []struct {
				model any
				where string
				arg   string
			}{
				{&entity.Config{}, "owner = ?", ownerForConnector(i.LocalID)},
				{&entity.ConnectorAccount{}, "connector_id = ?", i.LocalID},
				{&entity.ToolTag{}, "tool_path = ?", "/connectors/" + i.LocalID},
				{&entity.ToolPermission{}, "tool_path = ?", "/connectors/" + i.LocalID},
				{&entity.ConnectorCredentialPolicy{}, "connector_id = ?", i.LocalID},
				{&entity.ConnectorOperation{}, "connector_id = ?", i.LocalID},
				{&entity.ConnectorOpPref{}, "connector_id = ?", i.LocalID},
				{&entity.ConnectorRun{}, "connector_id = ?", i.LocalID},
			} {
				var n int64
				if e = tx.Model(probe.model).Where(probe.where, probe.arg).Count(&n).Error; e != nil {
					return e
				}
				if n != 0 {
					return ErrJoinConflict
				}
			}
			row = entity.Connector{ID: i.LocalID, Key: i.Kind, Label: req.Label, CreatedBy: i.Owner, Disabled: true}
			if e = tx.Create(&row).Error; e != nil {
				return e
			}
		} else {
			if e != nil || row.ID != i.LocalID || row.Key != i.Kind || row.CreatedBy != i.Owner || row.Label != *req.ExpectedLabel {
				return ErrJoinConflict
			}
			// CAS in the same transaction. Only label (and normal updated_at)
			// changes, including when local ACL/disabled state changes concurrently.
			res := tx.Model(&entity.Connector{}).Where("id = ? AND created_by = ? AND \"key\" = ? AND label = ?", i.LocalID, i.Owner, i.Kind, *req.ExpectedLabel).Update("label", req.Label)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrJoinConflict
			}
		}
		return tx.Create(&entity.ConnectorJoinReceipt{Receipt: req.Receipt, RequestDigest: fingerprint, LocalID: i.LocalID}).Error
	})
	if err != nil {
		if errors.Is(err, ErrJoinDenied) {
			return ConnectorJoinAck{}, ErrJoinDenied
		}
		// Do not expose database values, errors or connection strings to caller.
		return ConnectorJoinAck{}, ErrJoinConflict
	}
	return ack, nil
}

// EnsureJoinPortableConfigs seeds declared defaults on an authenticated
// imported disabled connector, and never copies remote schema or ACLs.
func (s *Service) EnsureJoinPortableConfigs(ctx context.Context, i JoinConnectorIdentity) error {
	if !joinIdentityValid(i) || s.cfgs == nil {
		return ErrJoinDenied
	}
	c, e := s.repo.Get(ctx, i.LocalID)
	if e != nil || c.Key != i.Kind || c.CreatedBy != i.Owner {
		return ErrJoinDenied
	}
	mod, ok := s.Module(i.Kind)
	if !ok || mod.Meta.Fixed || mod.OAuth != nil {
		return ErrJoinDenied
	}
	if !c.Disabled {
		for _, field := range mod.Configs {
			if _, ok = s.cfgs.Lookup(ownerForConnector(i.LocalID), field.Key); !ok {
				return ErrJoinDenied
			}
		}
		return nil
	}
	return s.cfgs.EnsureOwned(ctx, ownerForConnector(i.LocalID), mod.Configs...)
}
