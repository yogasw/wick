package configs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/replica"
	"gorm.io/gorm"
)

// These projections read the complete known persisted HTTP definition shape
// with unknown fields refused. They never instantiate or run remote recipes.
type portableCustomField struct {
	Key           string `json:"key"`
	Label         string `json:"label,omitempty"`
	Widget        string `json:"widget,omitempty"`
	Options       string `json:"options,omitempty"`
	Secret        bool   `json:"secret,omitempty"`
	Required      bool   `json:"required,omitempty"`
	Default       string `json:"default,omitempty"`
	Desc          string `json:"desc,omitempty"`
	Hidden        bool   `json:"hidden,omitempty"`
	SessionLocked bool   `json:"session_locked,omitempty"`
	Group         string `json:"group,omitempty"`
}
type portableCustomRequest struct {
	Method       string            `json:"method"`
	URLTemplate  string            `json:"url_template"`
	Headers      map[string]string `json:"headers,omitempty"`
	BodyTemplate string            `json:"body_template,omitempty"`
	ContentType  string            `json:"content_type,omitempty"`
	Multipart    json.RawMessage   `json:"multipart,omitempty"`
}
type portableCustomOp struct {
	Key         string                 `json:"key"`
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Destructive bool                   `json:"destructive"`
	Inputs      []portableCustomField  `json:"inputs"`
	Request     *portableCustomRequest `json:"request,omitempty"`
	MCPSource   json.RawMessage        `json:"mcp_source,omitempty"`
	VisibleWhen string                 `json:"visible_when,omitempty"`
}
type portableCustomCategory struct {
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Ops         []portableCustomOp `json:"ops"`
}
type portableCustomMeta struct {
	Category     string `json:"category,omitempty"`
	ServerID     string `json:"server_id,omitempty"`
	HealthOp     string `json:"health_op,omitempty"`
	HealthExpect string `json:"health_expect,omitempty"`
	PerUser      bool   `json:"per_user,omitempty"`
}
type portableConnectorSpec struct {
	fields               []portableField
	definition, endpoint string
}

func strictCustomJSON(raw string, out any) bool {
	if len(raw) == 0 || len(raw) > 128<<10 {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return false
	}
	var extra any
	return d.Decode(&extra) == io.EOF
}

var customFieldKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var baseURLPrefix = regexp.MustCompile(`^\{\{\s*\.cfg\.(base_url|api_url)\s*\}\}`)

// Reject dynamic authority, userinfo, non-HTTPS and obvious host-local
// endpoints. The exact configured endpoint must also match on both nodes.
func publicCustomEndpoint(raw string) (string, error) {
	if len(raw) == 0 || len(raw) > 512 || strings.ContainsAny(raw, "\\\r\n\t") {
		return "", ErrReplicaConnector
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return "", ErrReplicaConnector
	}
	host := strings.ToLower(u.Hostname())
	if strings.HasSuffix(host, ".") || !strings.Contains(host, ".") || net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".test") || strings.HasSuffix(host, ".invalid") {
		return "", ErrReplicaConnector
	}
	return raw, nil
}
func customOperationEndpoint(tx *gorm.DB, owner, raw string) (string, error) {
	if m := baseURLPrefix.FindStringSubmatch(raw); len(m) == 2 {
		suffix := raw[len(m[0]):]
		if suffix != "" && !strings.HasPrefix(suffix, "/") && !strings.HasPrefix(suffix, "?") {
			return "", ErrReplicaConnector
		}
		var row entity.Config
		if tx.Where("owner=? AND key=?", owner, m[1]).Take(&row).Error != nil || row.IsSecret {
			return "", ErrReplicaConnector
		}
		return publicCustomEndpoint(row.Value)
	}
	// Only literal scheme and authority: template expansion may occur in
	// path/query, never before the first path separator after the host.
	if !strings.HasPrefix(raw, "https://") {
		return "", ErrReplicaConnector
	}
	rest := raw[len("https://"):]
	i := strings.IndexAny(rest, "/?#")
	if i < 0 {
		i = len(rest)
	}
	authority := rest[:i]
	if strings.ContainsAny(authority, "{}\\@% \r\n\t") {
		return "", ErrReplicaConnector
	}
	return publicCustomEndpoint("https://" + authority)
}
func allowedCustomField(f portableCustomField) bool {
	if !customFieldKey.MatchString(f.Key) || f.Hidden || f.SessionLocked || f.Default != "" {
		return false
	}
	key := strings.ToLower(f.Key)
	for _, bad := range []string{"refresh", "oauth", "session", "cookie", "private_key", "signing", "ssh", "password", "passkey", "redirect", "endpoint", "host", "proxy", "path", "url"} {
		if strings.Contains(key, bad) {
			return false
		}
	}
	if f.Secret || f.Widget == "secret" {
		switch key {
		case "token", "api_token", "api_key", "bearer_token", "auth_token", "authorization", "secret", "access_key":
			return true
		}
		return false
	}
	switch key {
	case "account_id", "zone_id", "workspace_id", "tenant_id", "project_id", "default_owner", "default_repo", "default_project", "default_workspace", "username", "email":
		return true
	}
	return false
}
func (s *Service) customPortableSpec(tx *gorm.DB, i ReplicaConnectorIdentity) (portableConnectorSpec, bool, error) {
	var d entity.CustomConnector
	e := tx.Where("key=?", i.Kind).Take(&d).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return portableConnectorSpec{}, false, nil
	}
	if e != nil || d.CreatedBy != i.Owner || d.SingleInstance || d.AllowSessionConfig || (d.Source != entity.CustomConnectorSourceCurl && d.Source != entity.CustomConnectorSourceManual) {
		return portableConnectorSpec{}, true, ErrReplicaConnector
	}
	var cfg []portableCustomField
	var cats []portableCustomCategory
	var meta portableCustomMeta
	if !strictCustomJSON(d.Configs, &cfg) || !strictCustomJSON(d.Ops, &cats) || !strictCustomJSON(d.SourceMeta, &meta) || meta.ServerID != "" || meta.PerUser || len(cfg) > 64 || len(cats) > 64 {
		return portableConnectorSpec{}, true, ErrReplicaConnector
	}
	owner := "connector:" + i.LocalID
	var spec portableConnectorSpec
	blocked := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range cfg {
		if !customFieldKey.MatchString(f.Key) || seen[f.Key] {
			return spec, true, ErrReplicaConnector
		}
		seen[f.Key] = true
		// Never transfer or fingerprint a plaintext secret default out of core.
		if (f.Secret || f.Widget == "secret") && f.Default != "" {
			return spec, true, ErrReplicaConnector
		}
	}
	count := 0
	for _, cat := range cats {
		for _, op := range cat.Ops {
			count++
			if count > 128 || op.Request == nil || len(op.MCPSource) != 0 || len(op.Request.Multipart) != 0 {
				return spec, true, ErrReplicaConnector
			}
			endpoint, e := customOperationEndpoint(tx, owner, op.Request.URLTemplate)
			if e != nil {
				return spec, true, e
			}
			if spec.endpoint == "" {
				spec.endpoint = endpoint
			} else if spec.endpoint != endpoint {
				return spec, true, ErrReplicaConnector
			}
			if field, _, ok := strings.Cut(op.VisibleWhen, ":"); ok {
				blocked[strings.TrimSpace(field)] = true
			}
		}
	}
	if count == 0 {
		return spec, true, ErrReplicaConnector
	}
	for _, f := range cfg {
		if allowedCustomField(f) && !blocked[f.Key] {
			spec.fields = append(spec.fields, portableField{f.Key, f.Secret || f.Widget == "secret"})
		}
	}
	if len(spec.fields) == 0 || len(spec.fields) > 32 {
		return spec, true, ErrReplicaConnector
	}
	sort.Slice(spec.fields, func(i, j int) bool { return spec.fields[i].Key < spec.fields[j].Key })
	// Digest binds the exact approved executable declaration, not a name or
	// label match. Local definition IDs, ACL, and enabled state stay local.
	var c, o, m bytes.Buffer
	if json.Compact(&c, []byte(d.Configs)) != nil || json.Compact(&o, []byte(d.Ops)) != nil || json.Compact(&m, []byte(d.SourceMeta)) != nil {
		return spec, true, ErrReplicaConnector
	}
	body, e := json.Marshal([]string{"wick/custom-portability/v1", d.Key, string(d.Source), d.Name, d.Description, c.String(), o.String(), m.String()})
	if e != nil {
		return spec, true, ErrReplicaConnector
	}
	defer clear(body)
	spec.definition = replica.Fingerprint(body)
	s.mu.RLock()
	check := s.replicaCustomLoaded
	s.mu.RUnlock()
	if check == nil || !check(d.Key, spec.definition, d.Disabled) {
		return portableConnectorSpec{}, true, ErrReplicaConnector
	}
	return spec, true, nil
}

// ValidateReplicaCustomURLTemplate is the import-time structural check.
// Dynamic base URLs are still required to match on both installations
// before credentials may move; this check does not resolve or call a URL.
func ValidateReplicaCustomURLTemplate(raw string, defaults map[string]string) bool {
	if m := baseURLPrefix.FindStringSubmatch(raw); len(m) == 2 {
		suffix := raw[len(m[0]):]
		if suffix != "" && !strings.HasPrefix(suffix, "/") && !strings.HasPrefix(suffix, "?") {
			return false
		}
		v, ok := defaults[m[1]]
		if !ok {
			return false
		}
		if v == "" {
			return true
		}
		_, e := publicCustomEndpoint(v)
		return e == nil
	}
	if !strings.HasPrefix(raw, "https://") {
		return false
	}
	rest := raw[len("https://"):]
	i := strings.IndexAny(rest, "/?#")
	if i < 0 {
		i = len(rest)
	}
	authority := rest[:i]
	if strings.ContainsAny(authority, "{}\\@% \r\n\t") {
		return false
	}
	_, e := publicCustomEndpoint("https://" + authority)
	return e == nil
}

// The live custom service supplies an exact digest of the actually registered
// module. A changed definition that has not been reloaded cannot receive
// credentials, even when its DB declaration appears compatible.
func (s *Service) SetReplicaCustomLoaded(check func(string, string, bool) bool) {
	s.mu.Lock()
	s.replicaCustomLoaded = check
	s.mu.Unlock()
}
