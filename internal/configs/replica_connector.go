package configs

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
	"gorm.io/gorm"
)

var ErrReplicaConnector = errors.New("portable connector settings denied or conflicted")

// Reviewed ordinary connector fields only. No dynamic connector, session
// cookies, local service endpoints, OAuth refresh material, ACL or app config.
type portableField struct {
	Key    string
	Secret bool
}

func portableFields(kind string) []portableField {
	switch kind {
	case "github":
		return []portableField{{"default_owner", false}, {"default_repo", false}, {"token", true}}
	case "notion":
		return []portableField{{"token", true}}
	case "gitlab":
		return []portableField{{"default_project", false}, {"token", true}}
	case "bitbucket":
		return []portableField{{"api_token", true}, {"default_workspace", false}, {"email", true}}
	default:
		return nil
	}
}
func SupportsReplicaConnector(kind string) bool { return len(portableFields(kind)) > 0 }

type ReplicaConnectorIdentity struct {
	LocalID, Owner, StableID, Kind string
	RequireDisabled                bool
}
type replicaConnectorReceipt struct {
	Revision string `gorm:"primaryKey;type:varchar(64)"`
	LocalID  string `gorm:"not null;type:varchar(36)"`
}

func (replicaConnectorReceipt) TableName() string { return "wick_replica_connector_receipts" }
func (s *Service) PrepareReplicaConnector(ctx context.Context, authorize func(context.Context) error) error {
	if s == nil || s.repo == nil || authorize == nil || authorize(ctx) != nil {
		return ErrReplicaConnector
	}
	return s.repo.db.WithContext(ctx).AutoMigrate(&replicaConnectorReceipt{})
}
func validPortableIdentity(i ReplicaConnectorIdentity) bool {
	a, e := uuid.Parse(i.LocalID)
	b, f := uuid.Parse(i.Owner)
	return e == nil && f == nil && a != uuid.Nil && b != uuid.Nil && a.String() == i.LocalID && b.String() == i.Owner && replica.Digest(i.StableID) && replica.ValidID(i.Kind) && len(i.Kind) <= 100
}
func (s *Service) portableIdentity(tx *gorm.DB, i ReplicaConnectorIdentity) (portableConnectorSpec, error) {
	var bad portableConnectorSpec
	var c entity.Connector
	if tx.Select("id", "key", "created_by", "enable_sso", "multi_account", "disabled").Where("id=?", i.LocalID).Take(&c).Error != nil || c.Key != i.Kind || c.CreatedBy != i.Owner || c.EnableSSO || c.MultiAccount || (i.RequireDisabled && !c.Disabled) {
		return bad, ErrReplicaConnector
	}
	var u entity.User
	if tx.Select("id", "approved", "is_owner").Where("id=?", i.Owner).Take(&u).Error != nil || !u.Approved || !u.IsOwner {
		return bad, ErrReplicaConnector
	}
	for _, probe := range []struct {
		m     any
		where string
		arg   string
	}{{&entity.ConnectorAccount{}, "connector_id=?", i.LocalID}} {
		var n int64
		if tx.Model(probe.m).Where(probe.where, probe.arg).Count(&n).Error != nil || n != 0 {
			return bad, ErrReplicaConnector
		}
	}
	custom, found, e := s.customPortableSpec(tx, i)
	if e != nil {
		return bad, e
	}
	if found {
		return custom, nil
	}
	fields := portableFields(i.Kind)
	if len(fields) == 0 {
		return bad, ErrReplicaConnector
	}
	// Do not allow a public GitHub token to be transferred to an arbitrary
	// enterprise/local endpoint or an enterprise token to github.com.
	if i.Kind == "github" || i.Kind == "gitlab" || i.Kind == "bitbucket" {
		official := map[string]string{"github": "https://api.github.com", "gitlab": "https://gitlab.com", "bitbucket": "https://api.bitbucket.org/2.0"}[i.Kind]
		var endpoint entity.Config
		if tx.Where("owner=? AND key=?", "connector:"+i.LocalID, "base_url").Take(&endpoint).Error != nil || endpoint.IsSecret || (endpoint.Value != "" && endpoint.Value != official) {
			return bad, ErrReplicaConnector
		}
	}
	return portableConnectorSpec{fields: fields}, nil
}
func (s *Service) readPortable(tx *gorm.DB, i ReplicaConnectorIdentity) (replica.ConnectorSettings, []entity.Config, error) {
	var out replica.ConnectorSettings
	spec, e := s.portableIdentity(tx, i)
	if e != nil {
		return out, nil, ErrReplicaConnector
	}
	owner := "connector:" + i.LocalID
	s.mu.RLock()
	vault := s.enc
	s.mu.RUnlock()
	if vault == nil || vault.Disabled() {
		return out, nil, ErrReplicaConnector
	}
	out.Kind = i.Kind
	out.DefinitionSHA256 = spec.definition
	out.Endpoint = spec.endpoint
	rows := []entity.Config{}
	for _, f := range spec.fields {
		s.mu.RLock()
		m, ok := s.meta[ownerKey{Owner: owner, Key: f.Key}]
		s.mu.RUnlock()
		if !ok || m.IsSecret != f.Secret || m.Locked || m.Hidden || m.Internal || m.CanRegenerate || m.SessionLocked {
			return replica.ConnectorSettings{}, nil, ErrReplicaConnector
		}
		var row entity.Config
		if tx.Where("owner=? AND key=?", owner, f.Key).Take(&row).Error != nil || row.IsSecret != f.Secret || row.Locked || row.CanRegenerate || row.Type != m.Type {
			return replica.ConnectorSettings{}, nil, ErrReplicaConnector
		}
		plain := row.Value
		if f.Secret && plain != "" {
			if !enc.IsMasterToken(plain) {
				return replica.ConnectorSettings{}, nil, ErrReplicaConnector
			}
			var e error
			plain, e = vault.DecryptMaster(plain)
			if e != nil {
				return replica.ConnectorSettings{}, nil, ErrReplicaConnector
			}
		}
		if isAnyToken(plain) || len(plain) > 2048 {
			return replica.ConnectorSettings{}, nil, ErrReplicaConnector
		}
		out.Fields = append(out.Fields, replica.ConnectorSettingField{Key: f.Key, Secret: f.Secret, Value: plain})
		rows = append(rows, row)
	}
	if !replica.ValidConnectorSettings(replica.Key{Dataset: "connector-setting", ID: i.StableID}, out) {
		return replica.ConnectorSettings{}, nil, ErrReplicaConnector
	}
	return out, rows, nil
}

// CaptureReplicaConnector is core-internal; the caller MUST use the verified
// owner mapping and encrypt the result before returning across a process boundary.
func (s *Service) CaptureReplicaConnector(ctx context.Context, i ReplicaConnectorIdentity, authorize func(context.Context) error) (replica.ConnectorSettings, error) {
	if s == nil || !validPortableIdentity(i) || authorize == nil || authorize(ctx) != nil {
		return replica.ConnectorSettings{}, ErrReplicaConnector
	}
	unlock := s.lockReplicaUI("connector:"+i.LocalID, "")
	defer unlock()
	var out replica.ConnectorSettings
	e := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { var e error; out, _, e = s.readPortable(tx, i); return e })
	if e != nil || authorize(ctx) != nil {
		return replica.ConnectorSettings{}, ErrReplicaConnector
	}
	return out, nil
}

// ApplyReplicaConnector verifies the exact approved field set, compares the
// actual current plaintext with the caller's core-owned authenticated expected
// state, then updates all fields and receipt atomically. Imported secrets are
// always encrypted with the local vault. No credential or expected value is
// stored in the receipt table.
func (s *Service) ApplyReplicaConnector(ctx context.Context, i ReplicaConnectorIdentity, revision string, desired replica.ConnectorSettings, expect func(replica.ConnectorSettings) bool, authorize func(context.Context) error) (bool, error) {
	if s == nil || !validPortableIdentity(i) || !replica.Digest(revision) || expect == nil || authorize == nil || authorize(ctx) != nil || desired.Kind != i.Kind || !replica.ValidConnectorSettings(replica.Key{Dataset: "connector-setting", ID: i.StableID}, desired) {
		return false, ErrReplicaConnector
	}
	for _, v := range desired.Fields {
		if isAnyToken(v.Value) || s.validate("connector:"+i.LocalID, v.Key, v.Value) != nil {
			return false, ErrReplicaConnector
		}
	}
	unlock := s.lockReplicaUI("connector:"+i.LocalID, "")
	defer unlock()
	var updated []entity.Config
	var prior replica.ConnectorSettings
	duplicate := false
	e := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		spec, e := s.portableIdentity(tx, i)
		if authorize(ctx) != nil || e != nil || spec.definition != desired.DefinitionSHA256 || spec.endpoint != desired.Endpoint || len(spec.fields) != len(desired.Fields) {
			return ErrReplicaConnector
		}
		for n, f := range spec.fields {
			v := desired.Fields[n]
			if v.Key != f.Key || v.Secret != f.Secret {
				return ErrReplicaConnector
			}
		}
		var receipt replicaConnectorReceipt
		if e := tx.Where("revision=?", revision).Take(&receipt).Error; e == nil {
			if receipt.LocalID != i.LocalID {
				return ErrReplicaConnector
			}
			duplicate = true
			return nil
		} else if !errors.Is(e, gorm.ErrRecordNotFound) {
			return ErrReplicaConnector
		}
		current, rows, e := s.readPortable(tx, i)
		if e != nil || !expect(current) {
			return ErrReplicaConnector
		}
		prior = current
		s.mu.RLock()
		vault := s.enc
		s.mu.RUnlock()
		if vault == nil || vault.Disabled() {
			return ErrReplicaConnector
		}
		for n, row := range rows {
			v := desired.Fields[n]
			stored := v.Value
			if current.Fields[n].Value != v.Value {
				if v.Secret && stored != "" {
					stored, e = vault.EncryptMaster(v.Value)
					if e != nil || !enc.IsMasterToken(stored) {
						return ErrReplicaConnector
					}
				}
				q := tx.Model(&entity.Config{}).Where("owner=? AND key=? AND value=? AND is_secret=? AND locked=? AND can_regenerate=? AND type=?", row.Owner, row.Key, row.Value, row.IsSecret, false, false, row.Type).Update("value", stored)
				if q.Error != nil || q.RowsAffected != 1 {
					return ErrReplicaConnector
				}
			}
			row.Value = v.Value
			updated = append(updated, row)
		}
		if authorize(ctx) != nil {
			return ErrReplicaConnector
		}
		again, e := s.portableIdentity(tx, i)
		if e != nil || again.definition != spec.definition || again.endpoint != spec.endpoint {
			return ErrReplicaConnector
		}
		return tx.Create(&replicaConnectorReceipt{Revision: revision, LocalID: i.LocalID}).Error
	})
	if e != nil {
		return false, ErrReplicaConnector
	}
	if duplicate {
		return true, nil
	}
	for _, row := range updated {
		s.dropSnapshot(row.Owner, row.Key)
	}
	s.mu.Lock()
	for _, row := range updated {
		s.cache[ownerKey{Owner: row.Owner, Key: row.Key}] = row
	}
	hook := s.onChange
	s.mu.Unlock()
	unlock()
	if hook != nil {
		for n, row := range updated {
			if prior.Fields[n].Value != row.Value {
				hook(ctx, row.Owner, row.Key, prior.Fields[n].Value, row.Value)
			}
		}
	}
	return false, nil
}
func InitialPortableDefaults(p replica.ConnectorSettings) bool {
	for _, v := range p.Fields {
		if v.Value != "" {
			return false
		}
	}
	return len(p.Fields) > 0
}
