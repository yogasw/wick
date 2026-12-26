package configs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/rs/zerolog/log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pqwrap"

	"gorm.io/gorm"
)

// isAnyToken reports whether value is already an encryption token in
// either layer (per-user wick_enc_ or master wick_cenc_). Reused by
// reconcile / setOwned to skip double-encryption.
func isAnyToken(v string) bool { return enc.IsToken(v) || enc.IsMasterToken(v) }

// Encryptor is the subset of *enc.Service the configs layer uses for
// at-rest encryption of `secret`-tagged rows. Set once after boot via
// SetEncryptor; reconcile/setOwned check it before encrypting writes
// or decrypting reads.
type Encryptor interface {
	EncryptMaster(plain string) (string, error)
	DecryptMaster(token string) (string, error)
	Disabled() bool
}

// Service exposes typed, cached access to runtime variables. The cache
// is loaded once at startup by Bootstrap() and refreshed on every
// Set() / Regenerate() call, so reads never touch the DB.
type Service struct {
	repo *repo
	mu   sync.RWMutex
	// replicaUIWrite serializes the single explicitly replicated UI preference
	// with ordinary local writes so DB compare-and-set and cache agree.
	replicaUIWrite        sync.Mutex
	replicaConnectorWrite sync.Mutex
	replicaCustomLoaded   func(string, string, bool) bool
	cache                 map[ownerKey]entity.Config
	// meta tracks every declared row — app-level + module-declared —
	// keyed by (owner, key). It lets Missing() answer without re-
	// walking the registries.
	meta map[ownerKey]entity.Config
	// declOrder preserves the per-owner declaration order so ListOwned
	// returns rows in the same sequence as the module's Config struct.
	declOrder map[string][]string
	// enc encrypts `secret`-tagged values at rest. Nil until
	// SetEncryptor runs (after Bootstrap, since the master key is
	// itself a config row). When nil, secret values are stored
	// plaintext — same behaviour as before this layer existed.
	enc Encryptor
	// validators hold per-owner value checks, consulted by every write.
	// The hook lives HERE rather than in a handler because a config row
	// has three write doors — the manager SPA, the legacy form POST, and
	// the wickmanager MCP tool — and a rule enforced at only some of them
	// is not a rule. Keyed by owner; a nil or absent entry means "accept
	// whatever the declaration allows", which is what every owner did
	// before this existed.
	validators map[string]ConfigValidator
	// onChange is told about every write that changed a value (see
	// SetChangeHook). Nil = nobody listens.
	onChange ChangeHook
	// snap is a one-query snapshot of the whole configs table taken on the
	// first reconcile. Boot reconciles thousands of rows (app defaults plus
	// every connector instance); against a remote Postgres each row used to
	// cost ~6 sequential round trips. A row whose stored metadata already
	// matches its declaration is served from the snapshot with no query.
	// Entries are dropped on every write and the snapshot expires after
	// snapTTL so it never outlives boot by much.
	snap    map[ownerKey]entity.Config
	snapAt  time.Time
	snapErr bool
}

const snapTTL = 5 * time.Minute

// ChangeHook is told, after the write, that (owner, key) went from before
// to after (plaintext). ctx is the writer's, so it carries who wrote it.
type ChangeHook func(ctx context.Context, owner, key, before, after string)

// SetChangeHook wires h; nil turns it off. Call at boot, before the HTTP
// surface is serving.
func (s *Service) SetChangeHook(h ChangeHook) {
	s.mu.Lock()
	s.onChange = h
	s.mu.Unlock()
}

// ConfigValidator rejects an invalid value for one (key, value) pair of an
// owner's config. Returning an error aborts the write with that error
// surfaced to the caller; the stored value is left untouched.
//
// It is called with the value as submitted, before secret-keeping and
// encryption, so a validator sees exactly what the operator typed.
type ConfigValidator func(key, value string) error

// ownerKey is the composite cache key. Owner scopes the variable
// (app, tool, job); Key is the field name within that scope.
type ownerKey struct{ Owner, Key string }

func NewService(db *gorm.DB) *Service {
	return &Service{
		repo:       newRepo(db),
		cache:      make(map[ownerKey]entity.Config),
		meta:       make(map[ownerKey]entity.Config),
		declOrder:  make(map[string][]string),
		validators: make(map[string]ConfigValidator),
	}
}

// RegisterValidator installs owner's value validator, replacing any
// previous one. Call at boot, before the HTTP surface is serving.
func (s *Service) RegisterValidator(owner string, fn ConfigValidator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.validators == nil {
		s.validators = make(map[string]ConfigValidator)
	}
	s.validators[owner] = fn
}

// validate runs owner's validator, if one is registered.
func (s *Service) validate(owner, key, value string) error {
	if owner == "" {
		if fn := appValidators[key]; fn != nil {
			if err := fn(value); err != nil {
				return err
			}
		}
	}
	s.mu.RLock()
	fn := s.validators[owner]
	s.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(key, value)
}

// SetEncryptor wires the at-rest cipher. Call once at boot after the
// enc service is built (which itself depends on Bootstrap having
// reconciled the encryption_key row). After this point, every Set
// against an IsSecret row writes ciphertext to the DB and the cache
// holds the decrypted plaintext.
//
// Calling with a Disabled() encryptor is a no-op — the layer behaves
// as if SetEncryptor was never called.
func (s *Service) SetEncryptor(e Encryptor) {
	if e == nil || e.Disabled() {
		return
	}
	s.mu.Lock()
	s.enc = e
	// Two-pass walk over the cache (Bootstrap ran before this call,
	// so the encryptor was nil during reconcile and IsSecret rows
	// landed in the cache untouched):
	//   - wick_cenc_ tokens → decrypt into the cache so callers see
	//     plaintext via Get/GetOwned.
	//   - plaintext IsSecret rows → encrypt and persist so legacy
	//     installs migrate to ciphertext on this boot.
	type pending struct{ owner, key, value string }
	var toEncrypt []pending
	for k, row := range s.cache {
		m, ok := s.meta[k]
		if !ok || !m.IsSecret || row.Value == "" {
			continue
		}
		if k.Owner == "" && k.Key == KeyEncryptionKey {
			continue
		}
		if enc.IsMasterToken(row.Value) {
			plain, err := e.DecryptMaster(row.Value)
			if err != nil {
				continue
			}
			row.Value = plain
			s.cache[k] = row
			continue
		}
		if isAnyToken(row.Value) {
			continue
		}
		toEncrypt = append(toEncrypt, pending{owner: k.Owner, key: k.Key, value: row.Value})
	}
	s.mu.Unlock()
	for _, p := range toEncrypt {
		ct, err := e.EncryptMaster(p.value)
		if err != nil {
			continue
		}
		s.dropSnapshot(p.owner, p.key)
		_ = s.repo.SetValue(context.Background(), p.owner, p.key, ct)
	}
}

// Bootstrap reconciles the given extras plus the app-level defaults
// with the DB and seeds the in-memory cache. Pass module-declared
// Configs collected from every registered tool/job — wick assigns
// Owner before handing them off. Call once at startup, before
// anything else reads config.
func (s *Service) Bootstrap(ctx context.Context, extras ...entity.Config) error {
	if pqwrap.RemoteRequired() {
		master, _, err := pqwrap.CoreRemoteMaterial()
		clear(master)
		if err != nil {
			return err
		}
		row, err := s.repo.FindByOwnerKey(ctx, "", KeyEncryptionKey)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if row != nil && row.Value != "" {
			return errors.New("managed local master key must be retired before workspace RKMS boot")
		}
	}
	all := append([]entity.Config{}, appDefaults()...)
	all = append(all, extras...)
	for _, row := range all {
		if pqwrap.RemoteRequired() && row.Owner == "" && row.Key == KeyEncryptionKey {
			continue
		}
		if err := s.reconcile(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// EnsureOwned reconciles a runtime-declared set of rows for owner.
// Used when a connector / tool / job instance is created after boot:
// the caller stamps Owner on each row and hands them in; the rows that
// already exist are left alone (metadata is refreshed, value
// preserved), missing rows are created.
//
// The owner string scopes the rows — by convention "connector:{id}"
// for connector instances. Any owner string is accepted.
func (s *Service) EnsureOwned(ctx context.Context, owner string, rows ...entity.Config) error {
	for _, row := range rows {
		row.Owner = owner
		if err := s.reconcile(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// DeleteOwned removes every row scoped to owner from the DB and the
// in-memory cache. Used when a connector / tool / job instance is
// destroyed. Returns nil when owner has no rows.
func (s *Service) DeleteOwned(ctx context.Context, owner string) error {
	s.mu.Lock()
	for k := range s.snap {
		if k.Owner == owner {
			delete(s.snap, k)
		}
	}
	s.mu.Unlock()
	if err := s.repo.DeleteByOwner(ctx, owner); err != nil {
		return fmt.Errorf("delete configs for owner %q: %w", owner, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.cache {
		if k.Owner == owner {
			delete(s.cache, k)
		}
	}
	for k := range s.meta {
		if k.Owner == owner {
			delete(s.meta, k)
		}
	}
	delete(s.declOrder, owner)
	return nil
}

// DeleteOwnedKey removes one (owner, key) row from the DB and the
// in-memory cache. Used by one-shot migrations that retire a config
// key without touching siblings. Returns nil even when no such row
// existed — callers treat it as idempotent.
func (s *Service) DeleteOwnedKey(ctx context.Context, owner, key string) error {
	s.dropSnapshot(owner, key)
	if err := s.repo.DeleteByOwnerKey(ctx, owner, key); err != nil {
		return fmt.Errorf("delete config %s/%s: %w", owner, key, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ck := ownerKey{Owner: owner, Key: key}
	delete(s.cache, ck)
	delete(s.meta, ck)
	return nil
}

// snapshotRow returns the snapshot copy of (owner, key) when the
// snapshot is live. Loads it on first use.
func (s *Service) snapshotRow(ctx context.Context, owner, key string) (entity.Config, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapErr {
		return entity.Config{}, false
	}
	if s.snap == nil {
		rows, err := s.repo.ListAll(ctx)
		if err != nil {
			s.snapErr = true
			return entity.Config{}, false
		}
		s.snap = make(map[ownerKey]entity.Config, len(rows))
		for _, r := range rows {
			s.snap[ownerKey{Owner: r.Owner, Key: r.Key}] = r
		}
		s.snapAt = time.Now()
	}
	if time.Since(s.snapAt) > snapTTL {
		return entity.Config{}, false
	}
	r, ok := s.snap[ownerKey{Owner: owner, Key: key}]
	return r, ok
}

// dropSnapshot forgets (owner, key) so the next reconcile reads the DB.
func (s *Service) dropSnapshot(owner, key string) {
	s.mu.Lock()
	delete(s.snap, ownerKey{Owner: owner, Key: key})
	s.mu.Unlock()
}

// metaEqual reports whether stored metadata already matches the
// declaration, i.e. UpsertMeta would write nothing new.
func metaEqual(stored, decl entity.Config) bool {
	return normType(stored.Type) == normType(decl.Type) && stored.Options == decl.Options &&
		stored.IsSecret == decl.IsSecret && stored.CanRegenerate == decl.CanRegenerate &&
		stored.Locked == decl.Locked && stored.Required == decl.Required &&
		stored.Description == decl.Description
}

// normType treats an empty type as the column default "text": rows
// written through UpsertMeta can store "" while the declaration says
// "text" (or the reverse), which is the same thing.
func normType(t string) string {
	if t == "" {
		return "text"
	}
	return t
}

// metaDiff names the fields metaEqual found different (debug logging).
func metaDiff(stored, decl entity.Config) string {
	var d []string
	if normType(stored.Type) != normType(decl.Type) {
		d = append(d, "type")
	}
	if stored.Options != decl.Options {
		d = append(d, "options")
	}
	if stored.IsSecret != decl.IsSecret {
		d = append(d, "is_secret")
	}
	if stored.CanRegenerate != decl.CanRegenerate {
		d = append(d, "can_regenerate")
	}
	if stored.Locked != decl.Locked {
		d = append(d, "locked")
	}
	if stored.Required != decl.Required {
		d = append(d, "required")
	}
	if stored.Description != decl.Description {
		d = append(d, "description")
	}
	if len(d) == 0 {
		return "value-backfill"
	}
	return strings.Join(d, ",")
}

func (s *Service) reconcile(ctx context.Context, row entity.Config) error {
	if pqwrap.RemoteRequired() && row.Owner == "" && row.Key == KeyEncryptionKey {
		return errors.New("workspace RKMS master is not writable config")
	}
	// Fast path: row exists, metadata unchanged, no empty-value back-fill
	// due. Nothing to write, so serve it from the snapshot.
	if snap, ok := s.snapshotRow(ctx, row.Owner, row.Key); ok {
		if metaEqual(snap, row) && !(snap.Value == "" && row.Value != "" && !row.IsSecret) {
			return s.store(row, snap)
		}
		log.Debug().Str("owner", row.Owner).Str("key", row.Key).
			Str("diff", metaDiff(snap, row)).Msg("configs: reconcile writes (metadata changed)")
	}
	s.dropSnapshot(row.Owner, row.Key)
	existing, err := s.repo.FindByOwnerKey(ctx, row.Owner, row.Key)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("load config %s/%s: %w", row.Owner, row.Key, err)
	}
	// Fill Value from generator if the row is missing and a generator
	// exists for this key (app-level secrets). Otherwise keep whatever
	// the caller seeded in row.Value.
	value := row.Value
	if existing == nil {
		if gen, ok := generators[row.Key]; ok && row.Owner == "" {
			value = gen()
		}
		row.Value = value
	}
	if err := s.repo.UpsertMeta(ctx, &row); err != nil {
		return fmt.Errorf("upsert config %s/%s: %w", row.Owner, row.Key, err)
	}
	fresh, err := s.repo.FindByOwnerKey(ctx, row.Owner, row.Key)
	if err != nil {
		return fmt.Errorf("reload config %s/%s: %w", row.Owner, row.Key, err)
	}
	// UpsertMeta skips the value column on existing rows — restore the
	// seed so auto-generated secrets land in the cache even when the
	// row already existed (Bootstrap only runs the generator when
	// nothing was stored yet). New rows tagged secret get encrypted on
	// the seed write itself when the encryptor is wired (currently
	// only true for EnsureOwned post-boot — Bootstrap-time secrets
	// land plaintext, then SetEncryptor migrates them on the next
	// boot).
	if existing == nil {
		fresh.Value = value
		stored := value
		if value != "" && row.IsSecret && s.shouldEncrypt(row.Owner, row.Key) {
			if ct, encErr := s.enc.EncryptMaster(value); encErr == nil {
				stored = ct
			}
		}
		_ = s.repo.SetValue(ctx, row.Owner, row.Key, stored)
	} else if existing.Value == "" && value != "" && !row.IsSecret {
		// Back-fill: row existed but was seeded empty before the default
		// was defined. Apply the non-empty default now so operators see
		// sensible starting values without manual intervention.
		_ = s.repo.SetValue(ctx, row.Owner, row.Key, value)
		fresh.Value = value
	}
	return s.store(row, *fresh)
}

// store puts a reconciled row into the cache and the declaration maps.
func (s *Service) store(row entity.Config, stored entity.Config) error {
	fresh := &stored
	// Cache holds plaintext: reads via Get/GetOwned must return what
	// the admin pasted, not the ciphertext.
	if fresh.IsSecret && enc.IsMasterToken(fresh.Value) && s.enc != nil {
		if plain, decErr := s.enc.DecryptMaster(fresh.Value); decErr == nil {
			fresh.Value = plain
		}
	}
	k := ownerKey{Owner: row.Owner, Key: row.Key}
	s.mu.Lock()
	s.cache[k] = *fresh
	s.meta[k] = row
	// Track declaration order — append only on first encounter so
	// re-reconciliation (e.g. Set) does not duplicate the key.
	found := false
	for _, existing := range s.declOrder[row.Owner] {
		if existing == row.Key {
			found = true
			break
		}
	}
	if !found {
		s.declOrder[row.Owner] = append(s.declOrder[row.Owner], row.Key)
	}
	s.mu.Unlock()
	return nil
}

// Get returns the cached value for the app-level key (Owner=="").
// Callers should prefer typed accessors (AppURL, SessionSecret) so
// renames are compiler-enforced.
func (s *Service) Get(key string) string {
	return s.GetOwned("", key)
}

// GetOwned returns the cached value for (owner, key), or empty string
// if missing. Tool/job handlers use this via Ctx helpers; cross-owner
// reads are allowed but should be rare and intentional.
func (s *Service) GetOwned(owner, key string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cache[ownerKey{Owner: owner, Key: key}].Value
}

// Lookup returns the cached row for (owner, key) — value plus its metadata
// (IsSecret, Type, ...) — and whether such a row exists.
func (s *Service) Lookup(owner, key string) (entity.Config, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	row, ok := s.cache[ownerKey{Owner: owner, Key: key}]
	return row, ok
}

// envOverrideForUI shapes an env-supplied value into the form the UI
// widget for v.Type expects. For kvlist, the env var is a CSV (one
// origin per item) but the widget parses Value as a JSON array of
// {col: value} objects — without the conversion, the table renders
// "No rows yet" even though the override is live. Non-kvlist types
// pass through unchanged.
func envOverrideForUI(v entity.Config, raw string) string {
	if v.Type != "kvlist" {
		return raw
	}
	col := "value"
	if v.Options != "" {
		col = strings.SplitN(v.Options, "|", 2)[0]
	}
	rows := make([]map[string]string, 0)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		rows = append(rows, map[string]string{col: p})
	}
	out, err := json.Marshal(rows)
	if err != nil {
		return raw
	}
	return string(out)
}

// ListOwned returns every config scoped to owner in declaration order.
// Non-persisted metadata fields (Hidden, VisibleWhen, Options, …) are
// restored from the meta map because gorm:"-" tags strip them on DB
// round-trips.
func (s *Service) ListOwned(owner string) []entity.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := s.declOrder[owner]
	out := make([]entity.Config, 0, len(keys))
	for _, key := range keys {
		k := ownerKey{Owner: owner, Key: key}
		v, ok := s.cache[k]
		if !ok {
			continue
		}
		if m, ok := s.meta[k]; ok {
			v.Hidden = m.Hidden
			v.VisibleWhen = m.VisibleWhen
			v.ColOptions = m.ColOptions
			v.Group = m.Group
		}
		// App-level rows can be overridden by env. Surface the override
		// to the UI so the operator sees where the value comes from and
		// the input gets disabled — Set() rejects writes while live.
		if owner == "" {
			if envName, val, set := EnvOverrideFor(key); set {
				v.Value = envOverrideForUI(v, val)
				v.EnvOverride = envName
			}
		}
		out = append(out, v)
	}
	return out
}

// List returns every app-level variable. Kept for backward
// compatibility with the admin settings page.
func (s *Service) List() []entity.Config {
	return s.ListOwned("")
}

// Missing returns the keys of every Required row in owner that has
// no value stored. Tool handlers call this via Ctx.Missing() to
// render a "setup required" banner before doing any work.
func (s *Service) Missing(owner string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Snapshot this owner's current values so a visible_when predicate can
	// be evaluated against sibling fields. A field required only under a
	// condition (e.g. token when auth_mode=token) must not count as missing
	// while that condition is false, or the instance is stuck needs_setup.
	values := make(map[string]string)
	for k, c := range s.cache {
		if k.Owner == owner {
			values[k.Key] = c.Value
		}
	}

	var out []string
	for k, m := range s.meta {
		if k.Owner != owner || !m.Required {
			continue
		}
		if !entity.VisibleWhenMatches(m.VisibleWhen, values) {
			continue
		}
		if s.cache[k].Value == "" {
			out = append(out, k.Key)
		}
	}
	return out
}

// Set persists a new value for the app-level key and refreshes the
// cache. Returns an error if the key is unknown.
func (s *Service) Set(ctx context.Context, key, value string) error {
	s.mu.RLock()
	_, ok := s.meta[ownerKey{Owner: "", Key: key}]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown config key: %s", key)
	}
	return s.setOwned(ctx, "", key, value)
}

// SetOwned persists a new value for (owner, key) and refreshes the
// cache. Returns an error if that pair was never declared.
func (s *Service) SetOwned(ctx context.Context, owner, key, value string) error {
	s.mu.RLock()
	_, ok := s.meta[ownerKey{Owner: owner, Key: key}]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown config %s/%s", owner, key)
	}
	return s.setOwned(ctx, owner, key, value)
}

func (s *Service) setOwned(ctx context.Context, owner, key, value string) error {
	if pqwrap.RemoteRequired() && owner == "" && key == KeyEncryptionKey {
		return errors.New("workspace RKMS master is not writable config")
	}
	// Reject UI writes to env-overridden app-level rows. Without this
	// the admin would submit a new value, the request would succeed,
	// the cache would refresh, but the very next ListOwned() call
	// would swap the env value back in — confusing. Surface as an
	// error so the UI shows "✗ failed" instead.
	if owner == "" {
		if envName, _, set := EnvOverrideFor(key); set {
			return fmt.Errorf("config %q is overridden by the %s environment variable — unset it and restart to edit from the UI", key, envName)
		}
	}
	// IsSecret rows render as password inputs with a "leave blank to
	// keep" placeholder — an empty submit means the admin did not
	// touch the field, so don't clobber the stored value.
	if value == "" {
		s.mu.RLock()
		m, ok := s.meta[ownerKey{Owner: owner, Key: key}]
		s.mu.RUnlock()
		if ok && m.IsSecret {
			return nil
		}
	}
	// Validated after the keep-existing shortcut above (there is nothing to
	// check when the write is a no-op) and before anything is persisted or
	// encrypted, so a rejected value leaves the stored one exactly as it was.
	if err := s.validate(owner, key, value); err != nil {
		return err
	}
	stored := value
	plaintext := value
	if value != "" && !isAnyToken(value) && s.shouldEncrypt(owner, key) {
		ct, err := s.enc.EncryptMaster(value)
		if err != nil {
			return fmt.Errorf("encrypt %s/%s: %w", owner, key, err)
		}
		stored = ct
	}
	unlock := s.lockReplicaUI(owner, key)
	defer unlock()
	s.dropSnapshot(owner, key)
	if err := s.repo.SetValue(ctx, owner, key, stored); err != nil {
		return err
	}
	fresh, err := s.repo.FindByOwnerKey(ctx, owner, key)
	if err != nil {
		return err
	}
	// Cache holds plaintext (see reconcile). Reuse what we already
	// have — the just-written ciphertext would round-trip through
	// DecryptMaster, but skipping the call avoids a needless decrypt.
	fresh.Value = plaintext
	s.mu.Lock()
	before := s.cache[ownerKey{Owner: owner, Key: key}].Value
	s.cache[ownerKey{Owner: owner, Key: key}] = *fresh
	hook := s.onChange
	s.mu.Unlock()
	unlock()
	if hook != nil && before != plaintext {
		hook(ctx, owner, key, before, plaintext)
	}
	return nil
}

// ClearOwned empties the stored value for (owner, key). Unlike SetOwned
// with "", it bypasses the keep-on-empty shortcut for secret rows, so an
// admin can deliberately remove a stored secret. Refuses undeclared,
// locked and env-overridden rows.
func (s *Service) ClearOwned(ctx context.Context, owner, key string) error {
	ck := ownerKey{Owner: owner, Key: key}
	s.mu.RLock()
	m, ok := s.meta[ck]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown config %s/%s", owner, key)
	}
	if m.Locked {
		return fmt.Errorf("config %q is locked and cannot be cleared", key)
	}
	if owner == "" {
		if envName, _, set := EnvOverrideFor(key); set {
			return fmt.Errorf("config %q is overridden by the %s environment variable — unset it and restart to edit from the UI", key, envName)
		}
	}
	unlock := s.lockReplicaUI(owner, key)
	defer unlock()
	s.dropSnapshot(owner, key)
	if err := s.repo.SetValue(ctx, owner, key, ""); err != nil {
		return err
	}
	fresh, err := s.repo.FindByOwnerKey(ctx, owner, key)
	if err != nil {
		return err
	}
	fresh.Value = ""
	s.mu.Lock()
	s.cache[ck] = *fresh
	s.mu.Unlock()
	return nil
}

// shouldEncrypt reports whether (owner, key) is a secret row that the
// at-rest layer should encrypt. False when no encryptor is wired, the
// row is not declared IsSecret, or the row is the encryption_key
// itself (chicken-and-egg: it would need to decrypt itself to read).
func (s *Service) shouldEncrypt(owner, key string) bool {
	if s.enc == nil {
		return false
	}
	if owner == "" && key == KeyEncryptionKey {
		return false
	}
	s.mu.RLock()
	m, ok := s.meta[ownerKey{Owner: owner, Key: key}]
	s.mu.RUnlock()
	return ok && m.IsSecret
}

// Regenerate replaces an app-level key's value by running its
// registered generator. Fails if the key is unknown, has no
// generator, or is not flagged CanRegenerate.
func (s *Service) Regenerate(ctx context.Context, key string) error {
	s.mu.RLock()
	m, ok := s.meta[ownerKey{Owner: "", Key: key}]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown config key: %s", key)
	}
	gen, hasGen := generators[key]
	if !m.CanRegenerate || !hasGen {
		return fmt.Errorf("key %s is not regeneratable", key)
	}
	return s.Set(ctx, key, gen())
}

// ── typed accessors ──────────────────────────────────────────
// Add one per app-level key so callers don't pass string keys around.

func (s *Service) AppName() string        { return s.Get(KeyAppName) }
func (s *Service) AppDescription() string { return s.Get(KeyAppDescription) }
func (s *Service) SessionSecret() string  { return s.Get(KeySessionSecret) }

// SSORequired controls browser authentication independently of machine tokens.
func (s *Service) SSORequired() bool {
	if _, v, ok := EnvOverrideFor(KeySSORequired); ok {
		return v != "false"
	}
	return s.Get(KeySSORequired) == "true"
}

// PasskeyEnabled permits WebAuthn registration and optional standalone login.
func (s *Service) PasskeyEnabled() bool {
	if _, v, ok := EnvOverrideFor(KeyPasskeyEnabled); ok {
		return v == "true"
	}
	return s.Get(KeyPasskeyEnabled) == "true"
}

// PasskeyLoginEnabled allows a passkey as the only sign-in step on the login
// page. Off by default; enrolment and re-verification do not depend on it.
func (s *Service) PasskeyLoginEnabled() bool { return s.Get(KeyPasskeyLogin) == "true" }

// PasskeyRequired makes a passkey mandatory for every account (only while
// passkeys are enabled; the env override is the host's way back in).
func (s *Service) PasskeyRequired() bool {
	if _, v, ok := EnvOverrideFor(KeyPasskeyRequired); ok {
		return v == "true"
	}
	return s.Get(KeyPasskeyRequired) == "true"
}

// PasskeyPeriodicReverify controls the full-session gate independently of
// passkey enrollment, login, and all sensitive feature checks. A missing row
// preserves the previous secure default for existing installations.
func (s *Service) PasskeyPeriodicReverify() bool {
	return s.Get(KeyPasskeyPeriodicReverify) != "false"
}

// PasskeyReverifyHours is the configured interval for the periodic gate.
// A stored value outside 1..Max (including legacy 0) reads as the default.
func (s *Service) PasskeyReverifyHours() int {
	n, err := strconv.Atoi(strings.TrimSpace(s.Get(KeyPasskeyReverifyHours)))
	if err != nil || n < 1 || n > MaxPasskeyReverifyHours {
		return DefaultPasskeyReverifyHours
	}
	return n
}

func (s *Service) AdminPasswordChanged() bool { return s.Get(KeyAdminPasswordChanged) == "true" }

// AppURL returns the public URL. APP_URL env wins when set — lets the
// operator override the seeded localhost value without first reaching
// the admin UI (which is itself behind the host allowlist that uses
// this value). Falls back to the DB-stored value otherwise.
func (s *Service) AppURL() string {
	if _, v, ok := EnvOverrideFor(KeyAppURL); ok {
		return v
	}
	return s.Get(KeyAppURL)
}

// AllowedOrigins returns the extra URLs/hosts allowed alongside
// app_url. ALLOWED_ORIGINS env wins (comma-separated) for the same
// bootstrap reason as APP_URL — needed for LAN/Termux access before
// the admin UI is reachable. Falls back to the DB-stored kvlist
// (JSON array of {url: "..."}) otherwise.
func (s *Service) AllowedOrigins() []string {
	if _, v, ok := EnvOverrideFor(KeyAllowedOrigins); ok {
		out := make([]string, 0)
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	raw := strings.TrimSpace(s.Get(KeyAllowedOrigins))
	if raw == "" {
		return nil
	}
	var rows []map[string]string
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		return nil
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		for _, v := range row {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
				break
			}
		}
	}
	return out
}

// EncryptionKey returns the master key for the encrypted-fields layer.
// WICK_ENC_KEY in the environment wins when set — production deploys
// inject from a vault here so the secret never lands in the DB. Falls
// back to the DB-stored value (auto-generated on first boot via the
// generators map in spec.go).
func (s *Service) EncryptionKey() string {
	if pqwrap.RemoteRequired() {
		return ""
	}
	if _, v, ok := EnvOverrideFor(KeyEncryptionKey); ok {
		return v
	}
	return s.Get(KeyEncryptionKey)
}

// Profile returns the connector profile this instance should register
// at boot (full/agent/lite). Empty/unset falls back to DefaultProfile.
func (s *Service) Profile() string {
	if p := strings.TrimSpace(s.Get(KeyProfile)); p != "" {
		return p
	}
	return DefaultProfile
}

// EncryptSecret encrypts plain using the master key. Returns the
// wick_cenc_ token. No-op (returns plain) when no encryptor is wired
// or encryption is disabled.
func (s *Service) EncryptSecret(plain string) (string, error) {
	if plain == "" || isAnyToken(plain) {
		return plain, nil
	}
	s.mu.RLock()
	e := s.enc
	s.mu.RUnlock()
	if e == nil || e.Disabled() {
		return plain, nil
	}
	return e.EncryptMaster(plain)
}

// DecryptSecret decrypts a wick_cenc_ token back to plaintext. Returns
// the input unchanged when it is not a master token or no encryptor is
// wired.
func (s *Service) DecryptSecret(token string) (string, error) {
	if !enc.IsMasterToken(token) {
		return token, nil
	}
	s.mu.RLock()
	e := s.enc
	s.mu.RUnlock()
	if e == nil {
		return token, nil
	}
	return e.DecryptMaster(token)
}

// SensitivePasskeyRecoveryOverride honors the existing host-only break-glass
// setting, not a mutable dashboard setting. Normal route authorization remains.
func (s *Service) SensitivePasskeyRecoveryOverride() bool {
	_, v, ok := EnvOverrideFor(KeyPasskeyEnabled)
	return ok && v == "false"
}

func (s *Service) SensitivePasskeyRequired(gate string) bool {
	if strings.HasPrefix(gate, "plugin:") {
		gate = "plugins"
	}
	for _, v := range strings.Split(s.Get(KeyPasskeySensitiveRequired), ",") {
		if strings.TrimSpace(v) == gate {
			return true
		}
	}
	return false
}
