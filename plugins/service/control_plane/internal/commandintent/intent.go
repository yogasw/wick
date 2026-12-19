// Package commandintent implements an isolated owner approval primitive.
// It is not a browser endpoint, command signer, or dispatch authorization.
package commandintent

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

const (
	maxPending     = 32
	maxOrder       = 1<<53 - 1
	maxTimestampMS = 1<<53 - 1
	challengeTTL   = 60 * time.Second
	commandTTLMS   = 120_000
	clockSkewMS    = 5_000
)

var (
	ErrDenied = errors.New("command intent denied")
	idRE      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	ownerRE   = regexp.MustCompile(`^[A-Za-z0-9_.:@-]{1,128}$`)
	uuidRE    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	labelRE   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	rawURL    = base64.RawURLEncoding.Strict()
)

// Owner is supplied by an independently authenticated approval service, not
// recovered from the assertion body or a header supplied by Registry.
type Owner struct {
	Account, Subject string
}

// Config pins one already-registered ES256 credential at the independently
// deployed approval authority. Registration and account resolution are external.
type Config struct {
	Owner                    Owner
	Workspace, Origin, RPID  string
	CredentialID, UserHandle []byte
	PublicKey                *ecdsa.PublicKey
}

// Action mirrors the exact semantic fields signed by the v2 command mailbox.
// The caller must also verify the proposed command's pinned mailbox signature.
type Action struct {
	Workspace, Node, ID, Kind, Connector string
	Revision                             string // Empty only for the kinds with null revision.
	Order, IssuedAt, ExpiresAt           int64
}

type Challenge struct {
	ID, Value string // Value is canonical base64url WebAuthn challenge bytes.
	ExpiresAt int64
}

type Assertion struct {
	CredentialID, UserHandle      []byte
	ClientData, AuthenticatorData []byte
	Signature                     []byte // ASN.1 DER ES256 signature.
}

// Claim is local audit metadata, not a signed/verifiable bearer receipt or
// permission for a caller to dispatch. It intentionally contains no assertion.
type Claim struct {
	ID, ActionDigest string
	Owner            Owner
	ClaimedAt        int64
}

type Authority struct {
	db  *sql.DB
	cfg Config
	pin [32]byte
	now func() time.Time
}

func Open(ctx context.Context, db *sql.DB, cfg Config) (*Authority, error) {
	if db == nil || !cfg.valid() {
		return nil, ErrDenied
	}
	cfg.CredentialID = bytes.Clone(cfg.CredentialID)
	cfg.UserHandle = bytes.Clone(cfg.UserHandle)
	cfg.PublicKey = &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).Set(cfg.PublicKey.X), Y: new(big.Int).Set(cfg.PublicKey.Y)}
	pin, err := json.Marshal([]any{"wick-control-plane:intent-config:v1", cfg.Owner.Account, cfg.Owner.Subject,
		cfg.Workspace, cfg.Origin, cfg.RPID, cfg.CredentialID, cfg.UserHandle,
		elliptic.Marshal(cfg.PublicKey.Curve, cfg.PublicKey.X, cfg.PublicKey.Y)})
	if err != nil {
		return nil, ErrDenied
	}
	a := &Authority{db: db, cfg: cfg, pin: sha256.Sum256(pin), now: time.Now}
	conn, err := a.connection(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS main.wick_cp_intent_pin (
			slot INTEGER PRIMARY KEY CHECK(slot=1),
			pin BLOB NOT NULL CHECK(length(pin)=32),
			counter INTEGER NOT NULL CHECK(counter BETWEEN 0 AND 4294967295),
			last_time INTEGER NOT NULL CHECK(last_time>=0)
		) STRICT`,
		`CREATE TABLE IF NOT EXISTS main.wick_cp_intents (
			id TEXT PRIMARY KEY NOT NULL,
			challenge_hash BLOB NOT NULL CHECK(length(challenge_hash)=32),
			action_hash BLOB NOT NULL CHECK(length(action_hash)=32),
			expires INTEGER NOT NULL, action_expires INTEGER NOT NULL CHECK(action_expires>=expires), claimed INTEGER
		) STRICT`,
		`CREATE UNIQUE INDEX IF NOT EXISTS main.wick_cp_intent_claim_once
			ON wick_cp_intents(action_hash) WHERE claimed IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS main.wick_cp_signed_intent_receipts (
			id TEXT PRIMARY KEY NOT NULL,
			action_hash TEXT NOT NULL CHECK(length(action_hash)=64),
			claimed INTEGER NOT NULL, expires INTEGER NOT NULL CHECK(expires>claimed),
			signature BLOB NOT NULL CHECK(length(signature)=64)
		) STRICT`,
	} {
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO main.wick_cp_intent_pin VALUES(1,?,0,0)`, a.pin[:]); err != nil {
		return nil, err
	}
	var actual []byte
	if err = tx.QueryRowContext(ctx, `SELECT pin FROM main.wick_cp_intent_pin WHERE slot=1`).Scan(&actual); err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(actual, a.pin[:]) != 1 {
		return nil, ErrDenied
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return a, nil
}

func (cfg Config) valid() bool {
	if !ownerRE.MatchString(cfg.Owner.Account) || !ownerRE.MatchString(cfg.Owner.Subject) || !idRE.MatchString(cfg.Workspace) ||
		len(cfg.RPID) > 253 || cfg.Origin != "https://"+cfg.RPID || len(cfg.CredentialID) < 16 || len(cfg.CredentialID) > 1023 ||
		len(cfg.UserHandle) == 0 || len(cfg.UserHandle) > 64 || cfg.PublicKey == nil || cfg.PublicKey.Curve != elliptic.P256() ||
		cfg.PublicKey.X == nil || cfg.PublicKey.Y == nil || !elliptic.P256().IsOnCurve(cfg.PublicKey.X, cfg.PublicKey.Y) {
		return false
	}
	labels := strings.Split(cfg.RPID, ".")
	if len(labels) < 2 { // Stay in a same-host HTTPS DNS profile.
		return false
	}
	for _, label := range labels {
		if !labelRE.MatchString(label) {
			return false
		}
	}
	last := labels[len(labels)-1]
	return last[0] >= 'a' && last[0] <= 'z'
}

func (a *Authority) connection(ctx context.Context) (*sql.Conn, error) {
	conn, err := a.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*sql.Conn, error) {
		_ = conn.Close()
		return nil, err
	}
	var synchronous int
	var journal, location string
	if err := conn.QueryRowContext(ctx, `PRAGMA main.synchronous`).Scan(&synchronous); err != nil {
		return fail(err)
	}
	if err := conn.QueryRowContext(ctx, `PRAGMA main.journal_mode`).Scan(&journal); err != nil {
		return fail(err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&location); err != nil {
		return fail(err)
	}
	if synchronous < 2 || location == "" || (journal != "delete" && journal != "wal" && journal != "truncate" && journal != "persist") {
		return fail(fmt.Errorf("intent authority requires a dedicated on-disk SQLite database with FULL or EXTRA synchronous journaling"))
	}
	return conn, nil
}

func (a *Authority) digest(owner Owner, action Action, at int64) ([32]byte, error) {
	if owner != a.cfg.Owner || action.Workspace != a.cfg.Workspace {
		return [32]byte{}, ErrDenied
	}
	return digestAction(owner, action, at)
}

func digestAction(owner Owner, action Action, at int64) ([32]byte, error) {
	invalid := !idRE.MatchString(action.Node) || !uuidRE.MatchString(action.ID) || !idRE.MatchString(action.Connector) ||
		!idRE.MatchString(action.Workspace) || !ownerRE.MatchString(owner.Account) || !ownerRE.MatchString(owner.Subject) ||
		action.Order < 1 || action.Order > maxOrder || action.IssuedAt < 1 || action.IssuedAt > maxTimestampMS ||
		action.ExpiresAt < 1 || action.ExpiresAt > maxTimestampMS || action.IssuedAt > at+clockSkewMS ||
		action.ExpiresAt <= at || action.ExpiresAt <= action.IssuedAt || action.ExpiresAt-action.IssuedAt > commandTTLMS
	if invalid {
		return [32]byte{}, ErrDenied
	}
	var revision any
	switch action.Kind {
	case "connector.configure", "connector.add":
		if !idRE.MatchString(action.Revision) {
			return [32]byte{}, ErrDenied
		}
		revision = action.Revision
	case "connector.pause", "connector.remove":
		if action.Revision != "" {
			return [32]byte{}, ErrDenied
		}
	default:
		return [32]byte{}, ErrDenied
	}
	wire, err := json.Marshal([]any{"wick-control-plane:owner-intent:v1", owner.Account, owner.Subject,
		action.Workspace, action.Node, action.ID, action.Kind, action.Connector, revision,
		action.IssuedAt, action.ExpiresAt, action.Order})
	if err != nil {
		return [32]byte{}, ErrDenied
	}
	return sha256.Sum256(wire), nil
}

// Issue creates a random, short-lived approval challenge for exactly one
// action and owner. Only challenge and action digests enter durable storage.
func (a *Authority) Issue(ctx context.Context, owner Owner, action Action) (Challenge, error) {
	if a == nil {
		return Challenge{}, ErrDenied
	}
	at := a.now()
	actionHash, err := a.digest(owner, action, at.UnixMilli())
	if err != nil {
		return Challenge{}, err
	}
	expiry := min(action.ExpiresAt, at.Add(challengeTTL).UnixMilli())
	var random [48]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Challenge{}, err
	}
	id := rawURL.EncodeToString(random[:16])
	challengeInput := append([]byte("wick-control-plane:webauthn-challenge:v1\x00"), random[16:]...)
	challengeInput = append(challengeInput, actionHash[:]...)
	challenge := sha256.Sum256(challengeInput)
	hash := sha256.Sum256(challenge[:])
	conn, err := a.connection(ctx)
	if err != nil {
		return Challenge{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Challenge{}, err
	}
	defer tx.Rollback()
	current := a.now().UnixMilli()
	if current >= expiry || current < at.UnixMilli() {
		return Challenge{}, ErrDenied
	}
	res, err := tx.ExecContext(ctx, `UPDATE main.wick_cp_intent_pin SET last_time=? WHERE slot=1 AND pin=? AND last_time<=?`, current, a.pin[:], current)
	if err != nil {
		return Challenge{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Challenge{}, ErrDenied
	}
	// A claimed action remains fenced until its signed validity ends, not
	// merely until its shorter authentication challenge expires.
	if _, err = tx.ExecContext(ctx, `DELETE FROM main.wick_cp_intents WHERE
		(claimed IS NULL AND expires<=?) OR (claimed IS NOT NULL AND action_expires<=?)`, current, current); err != nil {
		return Challenge{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM main.wick_cp_signed_intent_receipts WHERE expires<=?`, current); err != nil {
		return Challenge{}, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_cp_intents`).Scan(&count); err != nil {
		return Challenge{}, err
	}
	if count >= maxPending {
		return Challenge{}, ErrDenied
	}
	res, err = tx.ExecContext(ctx, `INSERT INTO main.wick_cp_intents SELECT ?,?,?,?,?,NULL
		WHERE NOT EXISTS (SELECT 1 FROM main.wick_cp_intents WHERE action_hash=? AND claimed IS NOT NULL)`,
		id, hash[:], actionHash[:], expiry, action.ExpiresAt, actionHash[:])
	if err != nil {
		return Challenge{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Challenge{}, ErrDenied
	}
	if check := a.now().UnixMilli(); check < current || check >= expiry {
		return Challenge{}, ErrDenied
	}
	if err = tx.Commit(); err != nil {
		return Challenge{}, err
	}
	return Challenge{ID: id, Value: rawURL.EncodeToString(challenge[:]), ExpiresAt: expiry}, nil
}

// Consume verifies the registered ES256 assertion and atomically claims the
// matching challenge and advances the credential counter when supported.
func (a *Authority) Consume(ctx context.Context, owner Owner, action Action, id string, assertion Assertion) (Claim, error) {
	return a.consume(ctx, owner, action, id, assertion, nil)
}

// persist is internal only. It may add output to this transaction after all
// approval checks, but may not perform external effects.
func (a *Authority) consume(ctx context.Context, owner Owner, action Action, id string, assertion Assertion, persist func(context.Context, *sql.Tx, Claim) error) (Claim, error) {
	if a == nil || !canonicalLength(id, 16) {
		return Claim{}, ErrDenied
	}
	at := a.now().UnixMilli()
	actionHash, err := a.digest(owner, action, at)
	if err != nil {
		return Claim{}, err
	}
	challengeHash, counter, err := a.verify(assertion)
	if err != nil {
		return Claim{}, err
	}
	conn, err := a.connection(ctx)
	if err != nil {
		return Claim{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Claim{}, err
	}
	defer tx.Rollback()
	// Make the first statement a write: this acquires a SQLite writer lock
	// rather than making a stored challenge/counter read authorize stale state.
	res, err := tx.ExecContext(ctx, `UPDATE main.wick_cp_intents SET claimed=?
		WHERE id=? AND challenge_hash=? AND action_hash=? AND expires>? AND claimed IS NULL
		AND NOT EXISTS (SELECT 1 FROM main.wick_cp_intents WHERE action_hash=? AND claimed IS NOT NULL)`,
		at, id, challengeHash[:], actionHash[:], at, actionHash[:])
	if err != nil {
		return Claim{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Claim{}, ErrDenied
	}
	var expires int64
	if err = tx.QueryRowContext(ctx, `SELECT expires FROM main.wick_cp_intents WHERE id=?`, id).Scan(&expires); err != nil {
		return Claim{}, err
	}
	current := a.now().UnixMilli()
	if current >= expires || current < at {
		return Claim{}, ErrDenied
	}
	res, err = tx.ExecContext(ctx, `UPDATE main.wick_cp_intent_pin SET counter=?,last_time=? WHERE slot=1 AND pin=?
		AND last_time<=? AND ((?=0 AND counter=0) OR ? > counter)`, counter, current, a.pin[:], current, counter, counter)
	if err != nil {
		return Claim{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Claim{}, ErrDenied
	}
	claim := Claim{ID: id, ActionDigest: hex.EncodeToString(actionHash[:]), Owner: owner, ClaimedAt: at}
	if persist != nil {
		if err := persist(ctx, tx, claim); err != nil {
			return Claim{}, err
		}
	}
	check := a.now().UnixMilli()
	if check < current || check >= expires {
		return Claim{}, ErrDenied
	}
	if err = tx.Commit(); err != nil {
		return Claim{}, err
	}
	return claim, nil
}

func canonicalLength(value string, n int) bool {
	if len(value) != rawURL.EncodedLen(n) {
		return false
	}
	decoded, err := rawURL.DecodeString(value)
	return err == nil && len(decoded) == n && rawURL.EncodeToString(decoded) == value
}
