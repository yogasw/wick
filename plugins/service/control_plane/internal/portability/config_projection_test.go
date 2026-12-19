package portability

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestProjectConnectorConfigMetadataExactOwnerAndMetadataOnly(t *testing.T) {
	tx := projectionFixture(t)
	got, err := ProjectConnectorConfigMetadata(context.Background(), tx, []string{"B", "A"})
	want := []ConfigProjection{
		{ConnectorID: "A", ConfigRows: 3, SecretOrUnknownRows: 2},
		{ConnectorID: "B"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("projection = (%+v, %v), want %+v", got, err, want)
	}
	// A mistake such as SELECT * would evaluate the value expression and
	// fail. A successful projection must not select that column at all.
	var value string
	if err := tx.QueryRow("SELECT value FROM main.configs WHERE owner COLLATE BINARY = 'connector:A' LIMIT 1").Scan(&value); err == nil {
		t.Fatal("fixture unexpectedly permits reading configuration values")
	}
}

func TestProjectConnectorConfigMetadataRejectsUntrustedScopeShapes(t *testing.T) {
	tx := projectionFixture(t)
	ctx := context.Background()
	for _, ids := range [][]string{
		{"A", "A"},
		{"connector:A"},
		{"A%"},
		{"A' OR '1' = '1"},
		{strings.Repeat("a", 37)},
		make([]string, maxConfigProjectionConnectors+1),
	} {
		got, err := ProjectConnectorConfigMetadata(ctx, tx, ids)
		if !errors.Is(err, ErrConfigProjectionScope) || got != nil {
			t.Errorf("projection accepted invalid scope %q: (%+v, %v)", ids, got, err)
		}
	}
	// NOCASE columns must not resolve the unauthorized case variant.
	if got, err := ProjectConnectorConfigMetadata(ctx, tx, []string{"A", "a"}); !errors.Is(err, ErrConfigProjectionMissing) || got != nil {
		t.Fatalf("case alias leaked partial results: (%+v, %v)", got, err)
	}
	if got, err := ProjectConnectorConfigMetadata(ctx, tx, nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty scope = (%+v, %v), want empty slice", got, err)
	}
}

func projectionFixture(t *testing.T) *sql.Tx {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE connectors(id TEXT PRIMARY KEY COLLATE NOCASE);
		INSERT INTO connectors VALUES ('A'), ('B'), ('A-suffix'), ('C');
		CREATE TABLE config_fixture(owner TEXT COLLATE NOCASE, key TEXT, is_secret);
		INSERT INTO config_fixture VALUES
			('connector:A', 'public_flag', 0),
			('connector:A', 'secret_flag', 1),
			('connector:A', 'unknown_flag', NULL),
			('connector:a', 'case_alias', 1),
			('connector:A-suffix', 'wrong_instance', 1),
			('connector:C', 'not_authorized', 0),
			('Connector:A', 'case_prefix', 0),
			('connector:A ', 'trailing_space', 0),
			('', 'app_secret', 1),
			('some-tool', 'tool_config', 0);
		CREATE VIEW configs AS
			SELECT owner, key, is_secret, json_extract('poisoned fixture value', '$') AS value
			FROM config_fixture;
	`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}
