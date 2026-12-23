package custom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
	"gorm.io/gorm"
)

var ErrReplicaDefinition = errors.New("custom definition replica denied or conflicted")

type loadedReplicaDefinition struct {
	ID, Digest string
	Disabled   bool
}

func definitionFromRow(d *entity.CustomConnector) replica.ConnectorDefinition {
	return replica.ConnectorDefinition{Key: d.Key, Name: d.Name, Description: d.Description, Source: string(d.Source), Configs: json.RawMessage(d.Configs), Ops: json.RawMessage(d.Ops), SourceMeta: json.RawMessage(d.SourceMeta)}
}
func (s *Service) stampReplicaLoaded(d *entity.CustomConnector) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadedReplica == nil {
		s.loadedReplica = map[string]loadedReplicaDefinition{}
	}
	s.loadedReplica[d.Key] = loadedReplicaDefinition{d.ID, replica.DefinitionDigest(definitionFromRow(d)), d.Disabled}
}
func (s *Service) ReplicaDefinitionLoaded(key, digest string, disabled bool) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.loadedReplica[key]
	return ok && v.ID != "" && v.ID == s.keyToID[key] && v.Digest == digest && v.Disabled == disabled
}
func (s *Service) replicaOwner(ctx context.Context, id string) bool {
	u, e := uuid.Parse(id)
	if e != nil || u == uuid.Nil || u.String() != id {
		return false
	}
	var row entity.User
	return s.store.db.WithContext(ctx).Select("id", "approved", "is_owner").Where("id=?", id).Take(&row).Error == nil && row.Approved && row.IsOwner
}

var portableBodyTemplate = regexp.MustCompile(`^\{\{\s*\.(?:in|cfg)\.[a-z][a-z0-9_]*\s*\}\}$`)
var sensitiveURLQuery = regexp.MustCompile(`(?i)[?&](?:token|api[_-]?key|secret|password|access[_-]?token|auth)=([^&]*)`)
var configAuthTemplate = regexp.MustCompile(`^(?:(?:Bearer|Basic) )?\{\{\s*\.cfg\.([a-z][a-z0-9_]*)\s*\}\}$`)

func strictReplicaDefinitionJSON(raw json.RawMessage, out any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil {
		return false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return false
	}
	canon, e := json.Marshal(out)
	if e != nil {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, raw) == nil && bytes.Equal(compact.Bytes(), canon)
}
func validateReplicaDefinition(d replica.ConnectorDefinition) (*Draft, error) {
	if !replica.ValidConnectorDefinition(replica.Key{Dataset: "connector-definition", ID: strings.Repeat("a", 64)}, d) {
		return nil, ErrReplicaDefinition
	}
	var fs []DefField
	var ops []DefCategory
	var meta SourceMeta
	if !strictReplicaDefinitionJSON(d.Configs, &fs) || !strictReplicaDefinitionJSON(d.Ops, &ops) || !strictReplicaDefinitionJSON(d.SourceMeta, &meta) || meta.ServerID != "" || meta.PerUser {
		return nil, ErrReplicaDefinition
	}
	if meta.Category != "" {
		if _, ok := categoryCatalog[meta.Category]; !ok {
			return nil, ErrReplicaDefinition
		}
	}
	defaults := map[string]string{}
	secrets := map[string]bool{}
	for _, f := range fs {
		secret := f.Secret || f.Widget == "secret"
		key := strings.ToLower(f.Key)
		credentialLike := strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") || strings.Contains(key, "api_key") || strings.Contains(key, "auth") || strings.Contains(key, "cookie")
		if (secret || credentialLike) && f.Default != "" || f.Hidden || f.SessionLocked {
			return nil, ErrReplicaDefinition
		}
		defaults[f.Key] = f.Default
		secrets[f.Key] = secret
	}
	for _, category := range ops {
		for _, op := range category.Ops {
			if op.Request == nil || op.MCPSource != nil || op.Request.Multipart != nil || !configs.ValidateReplicaCustomURLTemplate(op.Request.URLTemplate, defaults) {
				return nil, ErrReplicaDefinition
			}
			body := strings.TrimSpace(op.Request.BodyTemplate)
			if body != "" && body != "{}" && body != "[]" && !portableBodyTemplate.MatchString(body) {
				return nil, ErrReplicaDefinition
			}
			for _, m := range sensitiveURLQuery.FindAllStringSubmatch(op.Request.URLTemplate, -1) {
				if len(m) != 2 || !portableBodyTemplate.MatchString(strings.TrimSpace(m[1])) {
					return nil, ErrReplicaDefinition
				}
			}
			for _, input := range op.Inputs {
				if (input.Secret || input.Widget == "secret") && input.Default != "" {
					return nil, ErrReplicaDefinition
				}
			}
			for name, value := range op.Request.Headers {
				n := strings.ToLower(name)
				if n == "cookie" || n == "set-cookie" || n == "proxy-authorization" {
					return nil, ErrReplicaDefinition
				}
				if n == "authorization" || strings.Contains(n, "token") || strings.Contains(n, "api-key") || strings.Contains(n, "api_key") || strings.Contains(n, "auth-key") || strings.Contains(n, "auth_key") || strings.Contains(n, "auth") || strings.Contains(n, "secret") {
					m := configAuthTemplate.FindStringSubmatch(value)
					if len(m) != 2 || !secrets[m[1]] {
						return nil, ErrReplicaDefinition
					}
				}
			}
		}
	}
	draft := &Draft{Key: d.Key, Name: d.Name, Description: d.Description, Source: d.Source, Category: meta.Category, HealthOp: meta.HealthOp, HealthExpect: meta.HealthExpect, Configs: fs, Ops: ops}
	if ValidateDraft(draft) != nil {
		return nil, ErrReplicaDefinition
	}
	return draft, nil
}

// Capture only owner's ordinary HTTP definition, not MCP server tokens or
// local ACLs. The actual loaded definition must agree with the database.
func (s *Service) CaptureReplicaDefinition(ctx context.Context, key, localID, owner string) (replica.ConnectorDefinition, error) {
	if s == nil || !s.replicaOwner(ctx, owner) {
		return replica.ConnectorDefinition{}, ErrReplicaDefinition
	}
	row, e := s.conns.Get(ctx, localID)
	if e != nil || row.Key != key || row.CreatedBy != owner || row.EnableSSO || row.MultiAccount {
		return replica.ConnectorDefinition{}, ErrReplicaDefinition
	}
	def, e := s.store.GetDefByKey(ctx, key)
	if e != nil || def.CreatedBy != owner || def.SingleInstance || def.AllowSessionConfig {
		return replica.ConnectorDefinition{}, ErrReplicaDefinition
	}
	d := definitionFromRow(def)
	if _, e = validateReplicaDefinition(d); e != nil || !s.ReplicaDefinitionLoaded(key, replica.DefinitionDigest(d), def.Disabled) {
		return replica.ConnectorDefinition{}, ErrReplicaDefinition
	}
	return d, nil
}

// Import only an owner-authorized, encrypted, immutable HTTP definition.
// Never replace a same-key definition, copy auth defaults or activate ops.
// A fresh definition is registered DISABLED, with no instance auto-seeded.
func (s *Service) ImportReplicaDefinition(ctx context.Context, d replica.ConnectorDefinition, owner string, authorize func(context.Context) error) (bool, error) {
	if s == nil || authorize == nil || authorize(ctx) != nil || !s.replicaOwner(ctx, owner) {
		return false, ErrReplicaDefinition
	}
	if _, e := validateReplicaDefinition(d); e != nil {
		return false, e
	}
	digest := replica.DefinitionDigest(d)
	old, e := s.store.GetDefByKey(ctx, d.Key)
	if e == nil {
		if old.CreatedBy != owner || old.SingleInstance || old.AllowSessionConfig || replica.DefinitionDigest(definitionFromRow(old)) != digest {
			return false, ErrReplicaDefinition
		}
		if s.ReplicaDefinitionLoaded(d.Key, digest, old.Disabled) {
			return true, nil
		}
		if !old.Disabled || s.registryHasKey(d.Key) {
			return false, ErrReplicaDefinition
		}
		if _, e = s.registerAndSeed(ctx, old); e != nil {
			return false, ErrReplicaDefinition
		}
		s.hideNewType(ctx, old)
		return true, nil
	}
	if !errors.Is(e, gorm.ErrRecordNotFound) || s.registryHasKey(d.Key) || authorize(ctx) != nil {
		return false, ErrReplicaDefinition
	}
	rows, e := s.conns.ListByKey(ctx, d.Key)
	if e != nil || len(rows) != 0 {
		return false, ErrReplicaDefinition
	}
	def := &entity.CustomConnector{Key: d.Key, Name: d.Name, Description: d.Description, Icon: defaultIcon(""), Source: entity.CustomConnectorSource(d.Source), SourceMeta: string(d.SourceMeta), Configs: string(d.Configs), Ops: string(d.Ops), CreatedBy: owner, Disabled: true}
	if e = s.store.CreateDef(ctx, def); e != nil {
		return false, ErrReplicaDefinition
	}
	if authorize(ctx) != nil {
		return false, ErrReplicaDefinition
	}
	if _, e = s.registerAndSeed(ctx, def); e != nil {
		return false, ErrReplicaDefinition
	}
	s.hideNewType(ctx, def)
	return false, nil
}
