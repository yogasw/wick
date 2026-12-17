package enc

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"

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
	for _, col := range columns {
		n, err := s.migrateColumn(db, col)
		if err != nil {
			return fmt.Errorf("PQ migration of %s.%s: %w", col.Table, col.Name, err)
		}
		if n > 0 {
			log.Info().Str("table", col.Table).Str("column", col.Name).Int("updated", n).Msg("PQ migration")
		}
	}
	return s.migrateHistory(db)
}

// History may contain pasted examples and expired credentials. Do not turn
// unauthenticated text into a trusted token or let it prevent startup.
func (s *Service) migrateHistory(db *gorm.DB) error {
	return pqstore.Once(db, s.pq, func() error {
		for _, name := range []string{"request_json", "response_json", "error_msg"} {
			col := pqstore.Column{Table: "connector_runs", Name: name, User: "user_id"}
			if _, err := s.migrateColumn(db, col); err != nil {
				return fmt.Errorf("PQ history migration: %w", err)
			}
		}
		return nil
	})
}

func (s *Service) migrateColumn(db *gorm.DB, col pqstore.Column) (int, error) {
	skipped := 0
	n, err := pqstore.Rewrite(db, col, func(value, user string) (string, error) {
		return s.upgradeText(value, user, &skipped)
	})
	if skipped != 0 {
		log.Warn().Str("table", col.Table).Str("column", col.Name).
			Int("unverified", skipped).Msg("PQ migration left unverified token candidates unchanged")
	}
	return n, err
}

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
			failure = fmt.Errorf("PQ wrapper verification failed")
			return token
		}
		return domain + base64.RawURLEncoding.EncodeToString(wrapped)
	})
	return out, failure
}
