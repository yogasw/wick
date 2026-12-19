package portability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const maxConfigProjectionConnectors = 128

var (
	ErrConfigProjectionScope   = errors.New("invalid connector configuration projection scope")
	ErrConfigProjectionMissing = errors.New("a connector in the configuration projection scope is missing")
)

// ConfigProjection is metadata, not an export. A row flagged as non-secret
// by the source is still not approved for export or connector import.
type ConfigProjection struct {
	ConnectorID         string `json:"connector_id"`
	ConfigRows          int64  `json:"config_rows"`
	SecretOrUnknownRows int64  `json:"secret_or_unknown_rows"`
}

// ProjectConnectorConfigMetadata counts configs owned by each exact
// connector:<id> owner in the current SQLite transaction. authorizedIDs must
// come from a previously authenticated, authorized server-side scope for
// ordinary connector instances. This function does not consult Wick ACLs.
// Use a read-only transaction if a standalone preview opens its own DB.
//
// It does not select values, keys, descriptions or options, including for
// records whose is_secret flag is false. It cannot authorize a transfer.
func ProjectConnectorConfigMetadata(ctx context.Context, tx *sql.Tx, authorizedIDs []string) ([]ConfigProjection, error) {
	if tx == nil || len(authorizedIDs) > maxConfigProjectionConnectors {
		return nil, ErrConfigProjectionScope
	}
	result := make([]ConfigProjection, 0, len(authorizedIDs))
	if len(authorizedIDs) == 0 {
		return result, nil
	}
	args, err := projectionArgs(authorizedIDs)
	if err != nil {
		return nil, err
	}

	// All variable data is bound; the only constructed SQL is a bounded
	// list of placeholder rows. Force binary comparison even in schemas
	// with SQLite NOCASE collation.
	values := strings.TrimSuffix(strings.Repeat("(?),", len(args)), ",")
	query := `
		WITH permitted(id) AS (VALUES ` + values + `)
		SELECT p.id, count(cfg.owner),
			count(CASE WHEN cfg.owner IS NOT NULL AND cfg.is_secret IS NOT 0 THEN 1 END)
		FROM permitted AS p
		JOIN main.connectors AS c ON c.id COLLATE BINARY = p.id
		LEFT JOIN main.configs AS cfg ON cfg.owner COLLATE BINARY = 'connector:' || p.id
		GROUP BY p.id COLLATE BINARY
		ORDER BY p.id COLLATE BINARY`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query connector configuration counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var item ConfigProjection
		if err := rows.Scan(&item.ConnectorID, &item.ConfigRows, &item.SecretOrUnknownRows); err != nil {
			return nil, fmt.Errorf("scan connector configuration counts: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read connector configuration counts: %w", err)
	}
	if len(result) != len(args) {
		return nil, ErrConfigProjectionMissing
	}
	return result, nil
}

func projectionArgs(ids []string) ([]any, error) {
	sorted := append([]string(nil), ids...)
	sort.Strings(sorted)
	args := make([]any, len(sorted))
	for i, id := range sorted {
		if !validProjectionID(id) || (i > 0 && sorted[i-1] == id) {
			return nil, ErrConfigProjectionScope
		}
		args[i] = id
	}
	return args, nil
}

// IDs are opaque and case-sensitive, but must be from the ordinary persisted
// connector namespace and never include the owner separator or SQL wildcards.
// The production schema caps connector IDs at 36 bytes.
func validProjectionID(id string) bool {
	if len(id) == 0 || len(id) > 36 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
