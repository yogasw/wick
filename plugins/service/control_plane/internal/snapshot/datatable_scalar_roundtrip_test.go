package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// This acceptance test supplies independent *synthetic* authorities. Nothing
// installs a permissive fallback authorizer in the plugin or its CLI.
func TestDataTableScalarIsolatedAcceptance(t *testing.T) {
	ctx := context.Background()
	scratch, err := os.MkdirTemp(offlineMemoryScratch(t), "wick-scalar-acceptance-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(scratch); err != nil {
			t.Errorf("remove synthetic scratch: %v", err)
		}
	})
	root := t.TempDir()
	source := filepath.Join(root, "source.sqlite")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rawSchema := `{"mode":"strict","columns":[{"id":"c1","type":"bool"},{"id":"c2","type":"int"},{"id":"c3","type":"int"},{"id":"c4","type":"string"}]}`
	_, err = db.Exec(`
		CREATE TABLE wick_data_tables(slug TEXT PRIMARY KEY,created_by TEXT,mode TEXT,schema_json TEXT);
		CREATE TABLE wick_data_table_rows(table_slug TEXT,id INTEGER,data TEXT,PRIMARY KEY(table_slug,id));
		INSERT INTO wick_data_tables VALUES('metrics','fixture-owner','strict',?),('other','separate-owner','strict',?);
		INSERT INTO wick_data_table_rows VALUES
			('metrics',1,'{"c1":true,"c2":4242,"c3":5151,"c4":"excluded-text-canary"}'),
			('metrics',2,'{"c1":false,"c2":-29,"c3":5152,"c4":"another-excluded-text"}'),
			('metrics',3,'{"c1":true,"c2":987654321,"c3":5153}'),
			('other',1,'{"c1":false,"c2":876543210,"c3":5154}');
	`, rawSchema, rawSchema)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	req := DataTableScalarRequest{
		Scope:  Scope{Workspace: "scalar-workspace", Dataset: DataTableScalarDataset, SourceNode: "source-node", Generation: 1, KeyVersion: 1},
		Source: source, Scratch: scratch, Slug: "metrics", OwnerID: "fixture-owner",
		ExpectedSchemaDigest: Digest([]byte(rawSchema)), RowIDs: []int64{1, 2},
		ReviewedColumns: []string{"c1", "c2", "c3"}, Exclude: []string{"c3"},
	}
	authorizeSource := func(_ context.Context, got DataTableScalarRequest) error {
		if !reflect.DeepEqual(got, req) {
			return ErrInventoryScope
		}
		return nil
	}
	denyReq := cloneScalarRequest(req)
	denyReq.RowIDs = []int64{1, 3}
	if got, err := ExportDataTableScalars(ctx, denyReq, authorizeSource); got != nil || !errors.Is(err, ErrInventoryScope) {
		t.Fatal("extra row escaped independent authorization")
	}
	calls := 0
	revokeSource := func(ctx context.Context, got DataTableScalarRequest) error {
		calls++
		if calls > 1 {
			return ErrInventoryScope
		}
		return authorizeSource(ctx, got)
	}
	if got, err := ExportDataTableScalars(ctx, req, revokeSource); got != nil || !errors.Is(err, ErrInventoryScope) || calls != 2 {
		t.Fatalf("revocation did not prevent release: calls=%d, err=%v", calls, err)
	}
	image, err := ExportDataTableScalars(ctx, req, authorizeSource)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(image)
	for _, forbidden := range []string{"excluded-text-canary", "another-excluded-text", "schema_json", "fixture-owner", "separate-owner", "wick_data_table_rows"} {
		if bytes.Contains(image, []byte(forbidden)) {
			t.Fatalf("unselected content in plaintext projection: %s", forbidden)
		}
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal(err)
	}
	defer clear(key[:])
	sealed, err := Seal(key[:], req.Scope, image)
	if err != nil {
		t.Fatal(err)
	}

	// In this fixture the authority is independent of the dataset key holder.
	// The signed digest plus the receiver policy must match before release.
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_765_000_000, 0)
	manifest := Manifest{Scope: req.Scope, Receiver: "isolated-receiver", Digest: Digest(sealed),
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()}
	policy := ReceiverPolicy{Workspace: req.Scope.Workspace, Dataset: req.Scope.Dataset, SourceNode: req.Scope.SourceNode,
		Receiver: "isolated-receiver", MinGeneration: 1, MinKeyVersion: 1}
	signature, err := SignManifest(authority, manifest)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(name string, value ReceiverPolicy, ciphertext []byte, at time.Time) {
		t.Helper()
		if got, _, err := StageApproved(at, &authority.PublicKey, value, key[:], manifest, signature, nil, ciphertext); err == nil || got != nil {
			t.Fatalf("accepted %s", name)
		}
	}
	wrongReceiver := policy
	wrongReceiver.Receiver = "different-receiver"
	reject("unapproved receiver", wrongReceiver, sealed, now)
	reject("expired grant", policy, sealed, now.Add(time.Minute))
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	reject("altered ciphertext", policy, tampered, now)
	staged, cursor, err := StageApproved(now, &authority.PublicKey, policy, key[:], manifest, signature, nil, sealed)
	if err != nil || !bytes.Equal(staged, image) {
		t.Fatalf("approved scalar image did not round-trip: %v", err)
	}
	clear(staged)
	if got, _, err := StageApproved(now, &authority.PublicKey, policy, key[:], manifest, signature, &cursor, sealed); err == nil || got != nil {
		t.Fatal("replay unexpectedly staged")
	}

	// Build the approved catalog independently of the quarantined artifact.
	expected, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer expected.Close()
	_, err = expected.Exec(`CREATE TABLE sync_scalar_rows(id INTEGER PRIMARY KEY CHECK(id>0)) STRICT;
	CREATE TABLE sync_scalar_cells(row_id INTEGER NOT NULL REFERENCES sync_scalar_rows(id), column_id TEXT NOT NULL,
	 kind TEXT NOT NULL CHECK(kind IN('bool','int')), value INTEGER NOT NULL,
	 CHECK(kind='int' OR value IN(0,1)), PRIMARY KEY(row_id,column_id)) STRICT;`)
	if err != nil {
		t.Fatal(err)
	}
	expectedDigest, err := OfflineSchemaDigest(ctx, expected)
	if err != nil {
		t.Fatal(err)
	}
	install := OfflineRestoreRequest{Scope: req.Scope, EnvelopeDigest: manifest.Digest, ExpectedSchema: expectedDigest,
		Destination: filepath.Join(scratch, "fresh-scalar-acceptance", "scalar.sqlite"), Scratch: scratch}
	authorizeDestination := func(_ context.Context, got OfflineRestoreRequest) error {
		if got != install {
			return ErrOfflineRestoreDenied
		}
		return ValidateApprovedManifest(now, &authority.PublicKey, policy, manifest, signature)
	}
	if err := InstallOfflineSnapshot(ctx, key[:], sealed, install, nil); !errors.Is(err, ErrOfflineRestoreDenied) {
		t.Fatalf("restore without independent approval: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(install.Destination)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("denied restore created destination")
	}
	if err := InstallOfflineSnapshot(ctx, key[:], sealed, install, authorizeDestination); err != nil {
		t.Fatal(err)
	}
	copied, err := sql.Open("sqlite", inventoryURI(install.Destination, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	type cell struct {
		id           int64
		column, kind string
		value        int64
	}
	wantCells := []cell{{1, "c1", "bool", 1}, {1, "c2", "int", 4242}, {2, "c1", "bool", 0}, {2, "c2", "int", -29}}
	rows, err := copied.QueryContext(ctx, "SELECT row_id,column_id,kind,value FROM sync_scalar_cells ORDER BY row_id,column_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var gotCells []cell
	for rows.Next() {
		var c cell
		if err := rows.Scan(&c.id, &c.column, &c.kind, &c.value); err != nil {
			t.Fatal(err)
		}
		gotCells = append(gotCells, c)
	}
	if rows.Err() != nil || !reflect.DeepEqual(gotCells, wantCells) {
		t.Fatal("detached readback differs from exact reviewed cells")
	}
	var n int
	if err := copied.QueryRowContext(ctx, "SELECT count(*) FROM sync_scalar_rows").Scan(&n); err != nil || n != len(req.RowIDs) {
		t.Fatal("unexpected row identities in detached projection")
	}
	if err := InstallOfflineSnapshot(ctx, key[:], sealed, install, authorizeDestination); !errors.Is(err, ErrOfflineRestoreDestination) {
		t.Fatalf("restore unexpectedly replaced isolated destination: %v", err)
	}
	after, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("acceptance runtime modified the source fixture")
	}
}
