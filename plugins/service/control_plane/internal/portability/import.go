// Package portability plans connector-account imports without handling secrets.
// The caller must authenticate envelopes and authorize access before invoking it.
package portability

import (
	"errors"
	"slices"
	"time"
)

type Endpoint struct {
	NodeID      string
	OwnerID     string
	ConnectorID string
	AccountID   string
}

func (e Endpoint) valid() bool {
	return e.NodeID != "" && e.OwnerID != "" && e.ConnectorID != "" && e.AccountID != ""
}

// Binding is immutable for a transfer lineage. ProviderAccount identifies the
// verified provider-side account, not a display name inferred from SQLite.
type Binding struct {
	WorkspaceID     string
	LineageID       string
	ConnectorKind   string
	ProviderAccount string
	Source          Endpoint
	Target          Endpoint
}

func (b Binding) valid() bool {
	return b.WorkspaceID != "" && b.LineageID != "" && b.ConnectorKind != "" &&
		b.ProviderAccount != "" && b.Source.valid() && b.Target.valid() &&
		b.Source.NodeID != b.Target.NodeID
}

type Portability string

const (
	Portable       Portability = "portable"
	DeviceBound    Portability = "device_bound"
	ReauthRequired Portability = "reauth_required"
)

// Candidate must come from authenticated metadata (e.g. verified AEAD
// additional data). Digest is the SHA-256 of the authenticated ciphertext,
// never of plaintext or an access token.
type Candidate struct {
	Binding       Binding
	Version       uint64
	GrantEpoch    uint64
	Digest        [32]byte
	Compatibility Portability
	ProviderScope []string
	ExpiresAt     time.Time
}

// Grant is an owner authorization loaded from authoritative state; callers
// must not construct it from node-supplied fields. Scope names are canonical
// literals from the provider adapter; no wildcard expansion is performed here.
type Grant struct {
	Binding              Binding
	Epoch                uint64
	ExpiresAt            time.Time
	AllowedProviderScope []string
	Revoked              bool
}

// Imported is authoritative destination state scoped to the immutable Binding.
// RevokedThrough is a retained tombstone: never reset it when removing a token.
type Imported struct {
	Binding        Binding
	Version        uint64
	Digest         [32]byte
	RevokedThrough uint64
}

type Decision string

const (
	RewrapAndInstall Decision = "rewrap_and_install"
	AlreadyInstalled Decision = "already_installed"
)

var (
	ErrBinding  = errors.New("connector account binding does not match")
	ErrGrant    = errors.New("connector share grant is not active")
	ErrReauth   = errors.New("connector account requires reauthorization")
	ErrStale    = errors.New("connector account version is stale or revoked")
	ErrConflict = errors.New("connector account version conflicts with installed record")
	ErrScope    = errors.New("connector account has an invalid or unapproved provider scope")
	ErrMetadata = errors.New("connector account envelope metadata is invalid")
)

// PlanImport authorizes no I/O. To install, call this under a transaction
// alongside the current grant, revocation watermark and destination row;
// commit the rewrapped value and new Imported state using compare-and-set.
func PlanImport(now time.Time, c Candidate, grant Grant, installed Imported) (Decision, error) {
	if now.IsZero() || c.Version == 0 || c.Digest == ([32]byte{}) {
		return "", ErrMetadata
	}
	if !c.Binding.valid() || grant.Binding != c.Binding ||
		(installed != (Imported{}) && installed.Binding != c.Binding) {
		return "", ErrBinding
	}
	if grant.Revoked || grant.Epoch == 0 || grant.Epoch != c.GrantEpoch ||
		!now.Before(grant.ExpiresAt) {
		return "", ErrGrant
	}
	if c.Version <= installed.RevokedThrough || c.Version < installed.Version {
		return "", ErrStale
	}
	if c.Compatibility != Portable || (!c.ExpiresAt.IsZero() && !now.Before(c.ExpiresAt)) {
		return "", ErrReauth
	}
	if !validScope(c.ProviderScope) || !validScope(grant.AllowedProviderScope) {
		return "", ErrScope
	}
	for _, scope := range c.ProviderScope {
		if !slices.Contains(grant.AllowedProviderScope, scope) {
			return "", ErrScope
		}
	}
	if c.Version == installed.Version {
		if c.Digest != installed.Digest {
			return "", ErrConflict
		}
		return AlreadyInstalled, nil
	}
	return RewrapAndInstall, nil
}

func validScope(scopes []string) bool {
	seen := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		if scope == "" || seen[scope] {
			return false
		}
		seen[scope] = true
	}
	return true
}

// RecordRevocation advances the minimum rejected version. Its caller must
// authenticate the issuer and atomically persist the result and remove any
// active credential it covers. Repeat and out-of-order notices are harmless.
func RecordRevocation(installed Imported, binding Binding, through uint64) (next Imported, removeActive bool, err error) {
	if !binding.valid() || (installed != (Imported{}) && installed.Binding != binding) {
		return installed, false, ErrBinding
	}
	if through == 0 {
		return installed, false, ErrMetadata
	}
	next = installed
	next.Binding = binding
	next.RevokedThrough = max(through, installed.RevokedThrough)
	return next, next.Version != 0 && next.Version <= next.RevokedThrough, nil
}
