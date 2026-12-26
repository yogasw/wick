package enc

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/pqstore"
	"github.com/yogasw/wick/internal/pqwrap"
)

// MigrateStored upgrades legacy secrets before the server accepts requests.
// Only the ciphertext changes. Never load or resave an entire ORM model.
func (s *Service) MigrateStored(db *gorm.DB) error {
	if s.disabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	lease, err := sqlitelifecycle.AcquireGORMMigrationIfProvisioned(ctx, db)
	cancel()
	if err != nil {
		return err
	}
	if lease != nil {
		defer lease.Close()
	}
	columns := []pqstore.Column{
		{Table: "configs", Name: "value"},
		{Table: "connector_accounts", Name: "access_token", User: "wick_user_id"},
		{Table: "connector_accounts", Name: "refresh_token", User: "wick_user_id"},
		{Table: "plugin_sources", Name: "pat"},
		{Table: "credential_requests", Name: "values", User: "requester_user_id"},
		{Table: "workflows", Name: "env_values", User: "created_by"},
		{Table: "agent_channels", Name: "config", User: "user_id"},
		{Table: "custom_connector_mcp_servers", Name: "auth_secret"},
		{Table: "custom_connector_mcp_servers", Name: "auth_headers"},
		{Table: "custom_connector_mcp_servers", Name: "auth_extra"},
		{Table: "custom_connector_mcp_servers", Name: "headers"},
	}
	var total migrationStats
	for _, col := range columns {
		st, err := s.migrateColumn(db, col)
		total.add(st)
		if err != nil {
			return fmt.Errorf("PQ migration of %s.%s: %w", col.Table, col.Name, err)
		}
	}
	err = s.migrateHistory(db, &total)
	total.log("PQ migration of stored records finished")
	return err
}

// migrationStats is summed per boot so every start leaves one line that
// says whether anything is still on the legacy format and why.
type migrationStats struct {
	updated, unverified, conflicts int
}

func (m *migrationStats) add(o migrationStats) {
	m.updated += o.updated
	m.unverified += o.unverified
	m.conflicts += o.conflicts
}

func (m migrationStats) log(msg string) {
	ev := log.Info()
	if m.unverified != 0 || m.conflicts != 0 {
		ev = log.Warn()
	}
	ev.Int("updated", m.updated).Int("unverified", m.unverified).
		Int("concurrent_skipped", m.conflicts).Msg(msg)
}

// History may contain pasted examples and expired credentials. Do not turn
// unauthenticated text into a trusted token or let it prevent startup.
func (s *Service) migrateHistory(db *gorm.DB, total *migrationStats) error {
	err := pqstore.Once(db, s.pq, func() error {
		conflicts := 0
		for _, name := range []string{"request_json", "response_json", "error_msg"} {
			col := pqstore.Column{Table: "connector_runs", Name: name, User: "user_id"}
			st, err := s.migrateColumn(db, col)
			total.add(st)
			conflicts += st.conflicts
			if err != nil {
				return err
			}
		}
		if conflicts != 0 {
			// Rows written while scanning are retried on the next boot
			// instead of being marked complete.
			return errHistoryRetry
		}
		return nil
	})
	if errors.Is(err, errVerify) {
		return fmt.Errorf("PQ history migration: %w", err)
	}
	if err != nil {
		log.Warn().Err(err).Msg("PQ history migration incomplete, retry on next boot")
	}
	return nil
}

var errHistoryRetry = errors.New("history rows changed during migration")

func (s *Service) migrateColumn(db *gorm.DB, col pqstore.Column) (migrationStats, error) {
	skipped := 0
	st, err := pqstore.Rewrite(db, col, func(value, user string) (string, error) {
		return s.upgradeText(value, user, &skipped)
	})
	out := migrationStats{updated: st.Updated, unverified: skipped, conflicts: st.Conflicts}
	if st.Updated > 0 || skipped > 0 || st.Conflicts > 0 {
		log.Info().Str("table", col.Table).Str("column", col.Name).Int("updated", st.Updated).
			Int("unverified", skipped).Int("concurrent_skipped", st.Conflicts).Msg("PQ migration")
	}
	return out, err
}

// errVerify means the freshly sealed value did not open back to the same
// bytes: the key material is broken and boot must stop.
var errVerify = errors.New("PQ wrapper verification failed")

var storedToken = regexp.MustCompile(`wick_c?enc_[A-Za-z0-9_-]+`)

// Replace only authenticated tokens, preserving all surrounding bytes,
// including JSON formatting, large numbers and unrelated plaintext.
func (s *Service) upgradeText(value, user string, skipped *int) (string, error) {
	var failure error
	out := storedToken.ReplaceAllStringFunc(value, func(token string) string {
		if failure != nil {
			return token
		}
		domain := Prefix
		if strings.HasPrefix(token, MasterPrefix) {
			domain = MasterPrefix
		}
		raw, err := base64.RawURLEncoding.DecodeString(token[len(domain):])
		if err == nil && pqwrap.Wrapped(raw) {
			return token
		}
		// Legacy GCM records contain at least a 12-byte nonce and a 16-byte tag.
		if err != nil || len(raw) < 28 {
			(*skipped)++
			return token
		}
		if domain == MasterPrefix {
			_, err = s.DecryptMaster(token)
		} else {
			_, err = s.DecryptValue(token, user)
		}
		if err != nil {
			(*skipped)++
			return token
		}
		// Preserve the exact inner ciphertext and all original key checks.
		wrapped := s.pq.Seal(domain, raw)
		proof, err := s.pq.Open(domain, wrapped, false)
		if err != nil || !bytes.Equal(proof, raw) {
			failure = errVerify
			return token
		}
		return domain + base64.RawURLEncoding.EncodeToString(wrapped)
	})
	return out, failure
}
