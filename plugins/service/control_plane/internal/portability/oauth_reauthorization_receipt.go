package portability

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const oauthReceiptLifetime = 5 * time.Minute

var ErrOAuthReauthorizationReceipt = errors.New("OAuth reauthorization receipt is not usable")

// OAuthReauthorizationBinding is independently resolved from the authorized
// recovery request and existing account, never echoed from callback fields.
// ProviderSubject is a verified upstream subject, not display name or email.
type OAuthReauthorizationBinding struct {
	Principal, Connector, Issuer, ClientID, ProviderSubject string
	Refresh                                                 RefreshReauthorizationRequest
}

type VerifiedOAuthReauthorizationReceipt struct {
	ID                  [32]byte
	Binding             OAuthReauthorizationBinding
	IssuedAt, ExpiresAt time.Time
}

// OAuthReceiptVerifier is the trusted provider/owner adapter. It must read a
// previously verified, server-issued receipt, verify the authenticated owner
// and current source/destination permissions, and reject revoked approvals.
// Do not run OAuth exchanges or consume provider state inside this transaction.
type OAuthReceiptVerifier func(context.Context, *sql.Tx, [32]byte) (VerifiedOAuthReauthorizationReceipt, error)

// InitOAuthReauthorizationReceipts is explicit setup of a replay table, not
// route registration or enabling provider authentication.
func InitOAuthReauthorizationReceipts(ctx context.Context, db *sql.DB, enabled bool) error {
	if !enabled || db == nil {
		return ErrOAuthReauthorizationReceipt
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.controlplane_oauth_receipts(
  digest BLOB PRIMARY KEY NOT NULL CHECK(length(digest)=32),
  consumed_at INTEGER NOT NULL
 ) WITHOUT ROWID`)
	if err != nil {
		return ErrOAuthReauthorizationReceipt
	}
	return nil
}

// ConsumeOAuthReauthorizationReceipt is intended for the Verify hook inside
// CommitRefreshReauthorization. Consumption and connector recovery must
// commit in the same transaction. Reuse of one receipt across lineages is
// rejected. It never stores a credential, issuer claim or callback code.
func ConsumeOAuthReauthorizationReceipt(ctx context.Context, tx *sql.Tx, enabled bool, now time.Time, expected OAuthReauthorizationBinding, ref [32]byte, verify OAuthReceiptVerifier) error {
	if !enabled || tx == nil || verify == nil || ctx.Err() != nil || now.IsZero() || ref == ([32]byte{}) ||
		!validOAuthReauthorizationBinding(expected) {
		return ErrOAuthReauthorizationReceipt
	}
	proof, err := verify(ctx, tx, ref)
	if err != nil || proof.ID != ref || proof.Binding != expected || proof.IssuedAt.IsZero() ||
		proof.IssuedAt.After(now) || !now.Before(proof.ExpiresAt) ||
		proof.ExpiresAt.Sub(proof.IssuedAt) > oauthReceiptLifetime || ctx.Err() != nil {
		return ErrOAuthReauthorizationReceipt
	}
	digest := sha256.Sum256(ref[:])
	row, err := tx.ExecContext(ctx, `INSERT INTO main.controlplane_oauth_receipts (digest,consumed_at)
 VALUES(?,?) ON CONFLICT(digest) DO NOTHING`, digest[:], now.Unix())
	if err != nil {
		return ErrOAuthReauthorizationReceipt
	}
	n, err := row.RowsAffected()
	if err != nil || n != 1 {
		return ErrOAuthReauthorizationReceipt
	}
	return nil
}

func validOAuthReauthorizationBinding(b OAuthReauthorizationBinding) bool {
	r := b.Refresh
	for _, value := range []string{b.Principal, b.Connector, b.Issuer, b.ClientID, b.ProviderSubject,
		r.PreviousLineage, r.PreviousNode, r.NextLineage, r.NextNode} {
		if value == "" || len(value) > 512 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
	}
	issuer, err := url.Parse(b.Issuer)
	return err == nil && issuer.Scheme == "https" && issuer.Hostname() != "" && issuer.User == nil &&
		issuer.RawQuery == "" && !issuer.ForceQuery && issuer.Fragment == "" && r.PreviousFence != 0 && r.PreviousLineage != r.NextLineage
}
