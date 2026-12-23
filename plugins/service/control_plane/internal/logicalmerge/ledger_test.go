package logicalmerge

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func sqliteFixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func sourceFixture(t *testing.T, db *sql.DB, sharedID, sharedLabel, uniqueLabel, collapse string) {
	t.Helper()
	_, err := db.Exec(`CREATE TABLE connectors(id TEXT PRIMARY KEY COLLATE NOCASE,key TEXT NOT NULL,label TEXT NOT NULL, disabled BOOL, allow_others_configure BOOL, created_by TEXT, description TEXT);
CREATE TABLE configs(owner TEXT COLLATE NOCASE,key TEXT COLLATE NOCASE,value TEXT,type TEXT,is_secret BOOL,locked BOOL,can_regenerate BOOL,required BOOL,PRIMARY KEY(owner,key));`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO connectors VALUES ('same-local','github',?,1,0,'local-admin','local description'),(?,'cloudflare',?,0,1,'local-admin','local guidance');`, uniqueLabel, sharedID, sharedLabel)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO configs VALUES ('', 'config_groups_collapsed', ?, 'bool',0,0,0,0), ('','app_url','local-only-host','url',0,0,0,0), ('','sso_required','true','bool',0,0,0,0), ('connector:same-local','api_token','synthetic-not-a-real-secret','text',1,0,0,0), ('connector:same-local','path','/local/path','text',0,0,0,0);`, collapse)
	if err != nil {
		t.Fatal(err)
	}
}

type fixtureTransport struct {
	aead       cipher.AEAD
	blobs      map[string][]byte
	signatures map[string][]byte
	private    map[string]ed25519.PrivateKey
	public     map[string]ed25519.PublicKey
}

func newTransport(t *testing.T) *fixtureTransport {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	transport := &fixtureTransport{aead: aead, blobs: map[string][]byte{}, signatures: map[string][]byte{}, private: map[string]ed25519.PrivateKey{}, public: map[string]ed25519.PublicKey{}}
	for _, actor := range []string{"kilo", "termux"} {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		transport.private[actor] = priv
		transport.public[actor] = pub
	}
	return transport
}

func (f *fixtureTransport) event(t *testing.T, p MetadataProjection, actor string, seq uint64, parents []string) Event {
	t.Helper()
	raw, err := json.Marshal(p.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, f.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	aad := []byte(p.Key.Dataset + "\x00" + p.Key.ID)
	ciphertext := f.aead.Seal(nonce, nonce, raw, aad)
	digest := sha256.Sum256(ciphertext)
	sum := hex.EncodeToString(digest[:])
	f.blobs[sum] = ciphertext
	r := Revision{Workspace: "workspace", Key: p.Key, Actor: actor, Seq: seq, Epoch: 1, Parents: parents, BlobSHA: sum}
	id, err := RevisionID(r)
	if err != nil {
		t.Fatal(err)
	}
	f.signatures[id] = ed25519.Sign(f.private[actor], []byte(id))
	return Event{ID: id, Revision: r}
}
func (f *fixtureTransport) verify(e Event) bool {
	return ed25519.Verify(f.public[e.Revision.Actor], []byte(e.ID), f.signatures[e.ID])
}
func (f *fixtureTransport) resolve(_ context.Context, e Event) (ResolvedMetadata, error) {
	raw, ok := f.blobs[e.Revision.BlobSHA]
	if !ok || len(raw) < f.aead.NonceSize() {
		return ResolvedMetadata{}, ErrDenied
	}
	nonce := raw[:f.aead.NonceSize()]
	data, err := f.aead.Open(nil, nonce, raw[f.aead.NonceSize():], []byte(e.Revision.Key.Dataset+"\x00"+e.Revision.Key.ID))
	if err != nil {
		return ResolvedMetadata{}, ErrDenied
	}
	m, err := DecodeMetadata(e.Revision.Key, data)
	if err != nil {
		return ResolvedMetadata{}, err
	}
	return ResolvedMetadata{Ciphertext: append([]byte(nil), raw...), Metadata: m}, nil
}
func readProjections(t *testing.T, db *sql.DB, mappings []ConnectorMapping) []MetadataProjection {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := ProjectMetadata(t.Context(), tx, mappings, true)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	switch table {
	case "wick_merge_events", "wick_merge_heads", "connectors":
	default:
		t.Fatal("bad fixture table")
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDetachedLedgerTwoIndependentWickSchemasMergeAndRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	a := sqliteFixture(t, filepath.Join(dir, "source-a.db"))
	b := sqliteFixture(t, filepath.Join(dir, "source-b.db"))
	sourceFixture(t, a, "k-source", "Shared Kilo", "Kilo only", "true")
	sourceFixture(t, b, "t-source", "Shared Termux", "Termux only", "false")
	if _, err := OpenDetachedLedger(ctx, a, "workspace"); !errors.Is(err, ErrLedgerScope) {
		t.Fatal("live-schema database accepted", err)
	}
	pa := readProjections(t, a, []ConnectorMapping{{"shared", "k-source", "cloudflare"}, {"kilo-only", "same-local", "github"}})
	pb := readProjections(t, b, []ConnectorMapping{{"shared", "t-source", "cloudflare"}, {"termux-only", "same-local", "github"}})
	f := newTransport(t)
	var eventsA, eventsB []Event
	for _, p := range pa {
		eventsA = append(eventsA, f.event(t, p, "kilo", 1, nil))
	}
	for _, p := range pb {
		eventsB = append(eventsB, f.event(t, p, "termux", 1, nil))
	}
	pathA, pathB := filepath.Join(dir, "detached-a.db"), filepath.Join(dir, "detached-b.db")
	dbA, dbB := sqliteFixture(t, pathA), sqliteFixture(t, pathB)
	ledgerA, err := OpenDetachedLedger(ctx, dbA, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	ledgerB, err := OpenDetachedLedger(ctx, dbB, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ledgerA.Apply(ctx, eventsA, f.verify, f.resolve); err != nil {
		t.Fatal(err)
	}
	if _, err = ledgerB.Apply(ctx, eventsB, f.verify, f.resolve); err != nil {
		t.Fatal(err)
	}
	headsA, err := ledgerA.Apply(ctx, eventsB, f.verify, f.resolve)
	if err != nil {
		t.Fatal(err)
	}
	headsB, err := ledgerB.Apply(ctx, eventsA, f.verify, f.resolve)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(headsA, headsB) || len(headsA) != 6 {
		t.Fatalf("replicas diverged %v %v", headsA, headsB)
	}
	conflicts := map[Key][]string{}
	labels := map[string]bool{}
	for _, h := range headsA {
		if h.Conflict {
			conflicts[h.Key] = append(conflicts[h.Key], h.RevisionID)
		}
		if h.Metadata != nil && h.Metadata.Label != "" {
			labels[h.Metadata.Label] = true
		}
	}
	if len(conflicts[Key{Dataset: "connector", ID: "shared"}]) != 2 || len(conflicts[Key{Dataset: "shared-setting", ID: ConfigGroupsCollapsed}]) != 2 ||
		!labels["Shared Kilo"] || !labels["Shared Termux"] || !labels["Kilo only"] || !labels["Termux only"] {
		t.Fatal("conflicting siblings or unique metadata lost")
	}
	// Both independent SQLite application databases are untouched. The label
	// "same-local" maps to two different stable records, not a name/ID match.
	for _, db := range []*sql.DB{a, b} {
		if countRows(t, db, "connectors") != 2 {
			t.Fatal("source DB changed")
		}
		var value string
		if err = db.QueryRow(`SELECT value FROM configs WHERE owner='connector:same-local' AND key='api_token'`).Scan(&value); err != nil || value != "synthetic-not-a-real-secret" {
			t.Fatal("source credential changed")
		}
		if err = db.QueryRow(`SELECT value FROM configs WHERE owner='' AND key='app_url'`).Scan(&value); err != nil || value != "local-only-host" {
			t.Fatal("device-local URL changed")
		}
	}
	// Restart both database handles and replay exact incoming events.
	dbA.Close()
	dbB.Close()
	dbA, dbB = sqliteFixture(t, pathA), sqliteFixture(t, pathB)
	ledgerA, err = OpenDetachedLedger(ctx, dbA, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	ledgerB, err = OpenDetachedLedger(ctx, dbB, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = OpenDetachedLedger(ctx, dbA, "another-workspace"); !errors.Is(err, ErrLedgerScope) {
		t.Fatal("wrong workspace accepted")
	}
	replayed, err := ledgerA.Apply(ctx, eventsB, f.verify, f.resolve)
	if err != nil || !reflect.DeepEqual(replayed, headsA) || countRows(t, dbA, "wick_merge_events") != 6 || countRows(t, dbA, "wick_merge_heads") != 6 {
		t.Fatal("replay duplicated or changed stage", err)
	}
	// Resolve the shared presentation setting against the exact conflict heads.
	key := Key{Dataset: "shared-setting", ID: ConfigGroupsCollapsed}
	yes := true
	resolution := f.event(t, MetadataProjection{key, Metadata{ConfigGroupsCollapsed: &yes}}, "kilo", 2, conflicts[key])
	if _, err = ledgerA.ApplyResolution(ctx, resolution, []string{conflicts[key][0]}, f.verify, f.resolve); !errors.Is(err, ErrStale) {
		t.Fatal("stale resolution accepted", err)
	}
	ra, err := ledgerA.ApplyResolution(ctx, resolution, conflicts[key], f.verify, f.resolve)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := ledgerB.Apply(ctx, []Event{resolution}, f.verify, f.resolve)
	if err != nil || !reflect.DeepEqual(ra, rb) {
		t.Fatal("resolution failed to converge", err)
	}
	for _, h := range ra {
		if h.Key == key && (h.Conflict || h.Metadata == nil || h.Metadata.ConfigGroupsCollapsed == nil || !*h.Metadata.ConfigGroupsCollapsed) {
			t.Fatal("setting not resolved")
		}
	}
	if countRows(t, dbA, "wick_merge_events") != 7 || countRows(t, dbA, "wick_merge_heads") != 5 {
		t.Fatal("unexpected ledger counts")
	}
	// No credentials, host paths, permission settings or source description
	// are present in detached projections.
	rows, err := dbA.Query(`SELECT projection FROM wick_merge_heads WHERE projection IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"synthetic-not", "local-only-host", "sso_required", "local guidance", "/local/path"} {
			if strings.Contains(raw, forbidden) {
				t.Fatal("device/secret data leaked")
			}
		}
	}
}

func TestDetachedLedgerAtomicDenialTamperAndTombstones(t *testing.T) {
	ctx := t.Context()
	db := sqliteFixture(t, filepath.Join(t.TempDir(), "detached.db"))
	ledger, err := OpenDetachedLedger(ctx, db, "workspace")
	if err != nil {
		t.Fatal(err)
	}
	f := newTransport(t)
	key := Key{Dataset: "connector", ID: "a"}
	a := f.event(t, MetadataProjection{key, Metadata{Kind: "github", Label: "A"}}, "kilo", 1, nil)
	b := f.event(t, MetadataProjection{Key{Dataset: "connector", ID: "b"}, Metadata{Kind: "github", Label: "B"}}, "termux", 1, nil)
	if _, err = ledger.Apply(ctx, []Event{a}, f.verify, f.resolve); err != nil {
		t.Fatal(err)
	}
	failResolve := func(ctx context.Context, e Event) (ResolvedMetadata, error) {
		r, err := f.resolve(ctx, e)
		if err == nil && e.ID == b.ID {
			r.Ciphertext[0] ^= 1
		}
		return r, err
	}
	if _, err = ledger.Apply(ctx, []Event{b}, f.verify, failResolve); !errors.Is(err, ErrDenied) {
		t.Fatal("wrong ciphertext accepted", err)
	}
	if countRows(t, db, "wick_merge_events") != 1 || countRows(t, db, "wick_merge_heads") != 1 {
		t.Fatal("failed batch persisted")
	}
	denyPrior := func(e Event) bool { return e.ID != a.ID && f.verify(e) }
	if _, err = ledger.Apply(ctx, []Event{b}, denyPrior, f.resolve); !errors.Is(err, ErrDenied) {
		t.Fatal("revoked persisted history applied", err)
	}
	// Unknown datasets are not accepted even for tombstones (no resolver).
	bad := Revision{Workspace: "workspace", Key: Key{Dataset: "connector-account", ID: "credential"}, Actor: "kilo", Seq: 1, Epoch: 1, Deleted: true}
	id, err := RevisionID(bad)
	if err != nil {
		t.Fatal(err)
	}
	f.signatures[id] = ed25519.Sign(f.private["kilo"], []byte(id))
	if _, err = ledger.Apply(ctx, []Event{{ID: id, Revision: bad}}, f.verify, f.resolve); !errors.Is(err, ErrDenied) {
		t.Fatal("credential tombstone accepted", err)
	}
	// Edit and deletion from different devices stay staged as both siblings.
	deletion := Revision{Workspace: "workspace", Key: key, Actor: "kilo", Seq: 2, Epoch: 1, Parents: []string{a.ID}, Deleted: true}
	id, err = RevisionID(deletion)
	if err != nil {
		t.Fatal(err)
	}
	f.signatures[id] = ed25519.Sign(f.private["kilo"], []byte(id))
	edit := f.event(t, MetadataProjection{key, Metadata{Kind: "github", Label: "Changed"}}, "termux", 1, []string{a.ID})
	got, err := ledger.Apply(ctx, []Event{{ID: id, Revision: deletion}, edit}, f.verify, f.resolve)
	if err != nil || len(got) != 2 {
		t.Fatal("delete edit not preserved", err)
	}
	if !got[0].Conflict || !got[1].Conflict || got[0].Deleted == got[1].Deleted {
		t.Fatal("tombstone conflict lost")
	}
	// The ledger treats persisted corruption as fail closed, not a new event.
	if _, err = db.Exec(`UPDATE wick_merge_events SET revision=? WHERE id=?`, []byte("{}"), a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.Apply(ctx, nil, f.verify, f.resolve); !errors.Is(err, ErrInvalid) {
		t.Fatal("corrupt persisted event accepted", err)
	}
}

func TestMetadataExactMappingsAndConfigFlags(t *testing.T) {
	db := sqliteFixture(t, filepath.Join(t.TempDir(), "source.db"))
	sourceFixture(t, db, "source", "Shared", "Unique", "true")
	ctx := t.Context()
	for _, mappings := range [][]ConnectorMapping{
		{{"record", "SOURCE", "cloudflare"}},
		{{"record", "source", "other"}},
		{{"record", "source", "cloudflare"}, {"record", "same-local", "github"}},
		{{"record", "source", "cloudflare"}, {"other-record", "source", "cloudflare"}},
	} {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ProjectMetadata(ctx, tx, mappings, false)
		tx.Rollback()
		if !errors.Is(err, ErrMetadataScope) || got != nil {
			t.Fatal("ambiguous mapping permitted", mappings, err)
		}
	}
	// Querying a forbidden value in this view would raise an SQL error. The
	// adapter only selects the exact app UI bool, never a connector raw value.
	if _, err := db.Exec(`ALTER TABLE configs RENAME TO config_fixture;
CREATE VIEW configs AS SELECT owner,key,type,is_secret,locked,can_regenerate,required,
CASE WHEN owner='' AND key='config_groups_collapsed' THEN value ELSE json_extract('poisoned fixture value','$') END AS value FROM config_fixture;`); err != nil {
		t.Fatal(err)
	}
	_ = readProjections(t, db, []ConnectorMapping{{"record", "source", "cloudflare"}})
	for _, flag := range []string{"is_secret", "locked", "can_regenerate", "required"} {
		if _, err := db.Exec("UPDATE config_fixture SET " + flag + "=1 WHERE owner='' AND key='config_groups_collapsed'"); err != nil {
			t.Fatal(err)
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ProjectMetadata(ctx, tx, nil, true)
		tx.Rollback()
		if !errors.Is(err, ErrMetadataScope) || got != nil {
			t.Fatal("protected config projected", flag, err)
		}
		if _, err = db.Exec("UPDATE config_fixture SET " + flag + "=0 WHERE owner='' AND key='config_groups_collapsed'"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMetadataDecodeRejectsUnexpectedFields(t *testing.T) {
	key := Key{Dataset: "connector", ID: "stable"}
	for _, raw := range []string{
		`{"kind":"github","label":"ok","credential":"fixture"}`,
		`{"kind":"github","label":"first","label":"second"}`,
		`{"kind":"github","label":"ok","config_groups_collapsed":true}`,
		`{"label":"ok","kind":"github"}`,
	} {
		if _, err := DecodeMetadata(key, []byte(raw)); !errors.Is(err, ErrMetadataScope) {
			t.Fatal("unexpected metadata accepted", raw)
		}
	}
	if _, err := DecodeMetadata(key, []byte(`{"kind":"github","label":"ok"}`)); err != nil {
		t.Fatal(err)
	}
}
