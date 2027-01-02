package oauth

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/credentialpause"

	"github.com/yogasw/wick/internal/entity"
)

// Repo wraps gorm with the queries the OAuth handler + token validator
// need. Kept narrow on purpose — this package is auth-critical, easier
// to reason about when the DB surface is small.
type Repo struct {
	db *gorm.DB
}

func NewRepo(db *gorm.DB) *Repo { return &Repo{db: db} }

// ── Clients (DCR) ────────────────────────────────────────────────────

func (r *Repo) CreateClient(ctx context.Context, c *entity.OAuthClient) error {
	return r.db.WithContext(ctx).Create(c).Error
}

func (r *Repo) GetClient(ctx context.Context, clientID string) (*entity.OAuthClient, error) {
	var c entity.OAuthClient
	err := r.db.WithContext(ctx).Where("client_id = ?", clientID).First(&c).Error
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// ── Authorization codes ──────────────────────────────────────────────

func (r *Repo) CreateAuthCode(ctx context.Context, c *entity.OAuthAuthorizationCode) error {
	return r.db.WithContext(ctx).Create(c).Error
}

// ConsumeAuthCode looks up an unused, unexpired code and marks it
// used in a single transaction so a replay can't race. Returns the
// row as it was right before flipping Used.
func (r *Repo) ConsumeAuthCode(ctx context.Context, code string, check func(*Repo, *entity.OAuthAuthorizationCode) error) (*entity.OAuthAuthorizationCode, error) {
	var row entity.OAuthAuthorizationCode
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("code = ? AND used = ? AND expires_at > ?", code, false, time.Now()).
			First(&row).Error; err != nil {
			return err
		}
		if err := check(NewRepo(tx), &row); err != nil {
			return err
		}
		return tx.Model(&entity.OAuthAuthorizationCode{}).
			Where("id = ?", row.ID).
			Update("used", true).Error
	})
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ── Tokens ───────────────────────────────────────────────────────────

func (r *Repo) CreateToken(ctx context.Context, t *entity.OAuthToken) error {
	return r.db.WithContext(ctx).Create(t).Error
}

func (r *Repo) FindActiveTokenByHash(ctx context.Context, hash string) (*entity.OAuthToken, error) {
	return r.findActiveToken(ctx, "token_hash = ?", hash)
}

func (r *Repo) findActiveToken(ctx context.Context, filter string, args ...any) (*entity.OAuthToken, error) {
	var t entity.OAuthToken
	err := r.db.WithContext(ctx).Where(filter, args...).
		Where("revoked_at IS NULL AND expires_at > ?", time.Now()).
		First(&t).Error
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// FindAnyTokenByHash returns the row regardless of revocation/expiry.
// Used by /token refresh to detect replay of a rotated refresh token
// (and revoke the chain).
func (r *Repo) FindAnyTokenByHash(ctx context.Context, hash string) (*entity.OAuthToken, error) {
	var t entity.OAuthToken
	err := r.db.WithContext(ctx).Where("token_hash = ?", hash).First(&t).Error
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// RevokeChain stamps RevokedAt on every token whose ParentTokenID
// transitively reaches the given root. Called when refresh-token
// reuse is detected so a leaked refresh + its descendants are all
// killed at once. Best-effort — small chains, no recursion limit.
func (r *Repo) RevokeChain(ctx context.Context, rootID string) error {
	now := time.Now()
	frontier := []string{rootID}
	visited := map[string]bool{}
	for len(frontier) > 0 {
		next := frontier[:0]
		for _, id := range frontier {
			if visited[id] {
				continue
			}
			visited[id] = true
			if err := r.db.WithContext(ctx).Model(&entity.OAuthToken{}).
				Where("id = ? AND revoked_at IS NULL", id).
				Update("revoked_at", &now).Error; err != nil {
				return err
			}
			var children []entity.OAuthToken
			if err := r.db.WithContext(ctx).
				Where("parent_token_id = ?", id).
				Find(&children).Error; err != nil {
				return err
			}
			for _, c := range children {
				next = append(next, c.ID)
			}
		}
		frontier = next
	}
	return nil
}

// MarkUsed stamps LastUsedAt on a token. Best-effort observability
// hook the bearer middleware fires after a successful auth.
func (r *Repo) MarkUsed(ctx context.Context, id string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&entity.OAuthToken{}).
		Where("id = ?", id).
		Update("last_used_at", &now).Error
}

// Revoke stamps RevokedAt on a single token row. Used when rotating
// refresh tokens: the old refresh is marked revoked the moment its
// successor is minted.
func (r *Repo) Revoke(ctx context.Context, id string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&entity.OAuthToken{}).
		Where("id = ? AND revoked_at IS NULL", id).
		Update("revoked_at", &now).Error
}

// ── Grants (per-user dashboard) ──────────────────────────────────────

// Grant is the aggregated view of one app the user has currently
// authorized — collapsing the underlying token rows down to the app
// metadata + lifetime markers the dashboard cares about.
type Grant struct {
	ClientID   string
	ClientName string
	GrantedAt  time.Time  // earliest CreatedAt across the active tokens
	LastUsedAt *time.Time // most recent LastUsedAt, nil if never
	TokenCount int        // unexpired access + refresh tokens
	PausedAt   *time.Time
	ResumedAt  *time.Time
}

// grantLastUsed includes expired access tokens and rotated refresh tokens.
// Either may hold the newest usage timestamp after it leaves the active set.
const grantLastUsed = `(SELECT MAX(lu.last_used_at)
                           FROM oauth_tokens lu
                          WHERE lu.user_id = t.user_id AND lu.client_id = t.client_id) AS last_used_at`

// ListGrantsByUser returns one Grant per app the user has currently
// authorized. "Currently" = at least one non-revoked, non-expired
// token row of either kind. A manual pause stays visible after
// expiry so the owner can Resume or Disconnect it.
//
// Ordered newest-grant first so the dashboard reads chronologically.
//
// Implementation notes: SQLite returns MIN/MAX of TIMESTAMP columns
// as raw strings (the driver only auto-parses real columns, not
// aggregate expressions), so we scan those into strings and parse
// them in Go. ParseAggregateTime accepts both SQLite's "YYYY-MM-DD
// HH:MM:SS[.fff]" and Postgres's RFC3339 — the same code works on
// either backend without runtime feature detection.
func (r *Repo) ListGrantsByUser(ctx context.Context, userID string) ([]Grant, error) {
	return r.listGrants(ctx, userID, "")
}

func (r *Repo) listGrants(ctx context.Context, userID, clientID string) ([]Grant, error) {
	type row struct {
		ClientID   string
		ClientName string
		GrantedAt  string  // raw timestamp string (parsed below)
		LastUsedAt *string // null when never used
		TokenCount int
		PausedAt   *time.Time
		ResumedAt  *time.Time
	}
	var rows []row
	now := time.Now()
	q := r.db.WithContext(ctx).
		Table("oauth_tokens AS t").
		Select(`t.client_id            AS client_id,
		         c.name                AS client_name,
		         MIN(t.created_at)     AS granted_at,
		         `+grantLastUsed+`,
		         SUM(CASE WHEN t.expires_at > ? THEN 1 ELSE 0 END) AS token_count,
		         a.paused_at, a.resumed_at`, now).
		Joins("JOIN oauth_clients c ON c.client_id = t.client_id").
		Joins("LEFT JOIN oauth_grant_access a ON a.user_id = t.user_id AND a.client_id = t.client_id").
		Where("t.user_id = ? AND t.revoked_at IS NULL", userID).
		Where("t.expires_at > ? OR a.paused_at IS NOT NULL", now)
	if clientID != "" {
		q = q.Where("t.client_id = ?", clientID)
	}
	err := q.Group("t.user_id, t.client_id, c.name, a.paused_at, a.resumed_at").
		Order("MIN(t.created_at) DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]Grant, len(rows))
	for i, x := range rows {
		grantedAt, _ := ParseAggregateTime(x.GrantedAt)
		var lastUsed *time.Time
		if x.LastUsedAt != nil {
			if t, ok := ParseAggregateTime(*x.LastUsedAt); ok {
				lastUsed = &t
			}
		}
		out[i] = Grant{
			ClientID:   x.ClientID,
			ClientName: x.ClientName,
			GrantedAt:  grantedAt,
			LastUsedAt: lastUsed,
			TokenCount: x.TokenCount,
			PausedAt:   x.PausedAt,
			ResumedAt:  x.ResumedAt,
		}
	}
	return out, nil
}

// ParseAggregateTime tries the layouts SQLite and Postgres use when
// returning aggregate timestamp expressions. Returns the zero time
// + false when none match — the caller treats that as "unknown" and
// renders accordingly.
func ParseAggregateTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// RevokeAllForUserClient revokes every active token (access + refresh)
// the user holds for the given client. Used by the profile
// "Disconnect" button — once the user clicks it, the client must
// re-run the OAuth dance to regain access. Idempotent.
func (r *Repo) RevokeAllForUserClient(ctx context.Context, userID, clientID string) error {
	return r.withGrantUpdate(ctx, clientID, func(tx *gorm.DB) error {
		now := time.Now()
		if err := tx.Model(&entity.OAuthToken{}).
			Where("user_id = ? AND client_id = ? AND revoked_at IS NULL", userID, clientID).
			Update("revoked_at", &now).Error; err != nil {
			return err
		}
		return tx.Delete(&entity.OAuthGrantAccess{UserID: userID, ClientID: clientID}).Error
	})
}

// SetGrantPaused changes only the current user's grant for the named client.
func (r *Repo) SetGrantPaused(ctx context.Context, userID, clientID string, paused bool) error {
	return r.withGrantUpdate(ctx, clientID, func(tx *gorm.DB) error {
		grants, err := NewRepo(tx).listGrants(ctx, userID, clientID)
		if err != nil {
			return err
		}
		if len(grants) == 0 {
			return gorm.ErrRecordNotFound
		}
		now := time.Now()
		state := entity.OAuthGrantAccess{UserID: userID, ClientID: clientID}
		columns := []string{"paused_at"}
		if paused {
			state.PausedAt = &now
		} else {
			state.ResumedAt = &now
			columns = append(columns, "resumed_at")
		}
		return tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "user_id"}, {Name: "client_id"}},
			DoUpdates: clause.AssignmentColumns(columns),
		}).Create(&state).Error
	})
}

func (r *Repo) withGrantUpdate(ctx context.Context, clientID string, change func(*gorm.DB) error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialize state changes with Disconnect. A no-op write locks the
		// client row on Postgres and takes the writer lock on SQLite.
		if err := tx.Model(&entity.OAuthClient{}).Where("client_id = ?", clientID).
			UpdateColumn("client_id", gorm.Expr("client_id")).Error; err != nil {
			return err
		}
		return change(tx)
	})
}

// requireGrantNotPaused is the per-request check for an access token. It
// reads only the manual pause flag: an access token lives far shorter than
// the smallest inactivity period and is minted only after a full
// requireGrantActive check, so it cannot cross the idle threshold itself.
func (r *Repo) requireGrantNotPaused(ctx context.Context, userID, clientID string) error {
	var state entity.OAuthGrantAccess
	err := r.db.WithContext(ctx).Select("paused_at").
		Where("user_id = ? AND client_id = ?", userID, clientID).
		Limit(1).Find(&state).Error
	if err != nil {
		return err
	}
	if state.PausedAt != nil {
		return credentialpause.ErrPaused
	}
	return nil
}

// GrantStatus reports the pause status of the user's grant for one client.
// An empty status means the grant is active or does not exist.
func (r *Repo) GrantStatus(ctx context.Context, userID, clientID string) (credentialpause.Status, error) {
	grants, err := r.listGrants(ctx, userID, clientID)
	if err != nil || len(grants) == 0 {
		return "", err
	}
	g := grants[0]
	days, err := credentialpause.IdleDays(ctx, r.db, userID)
	if err != nil {
		return "", err
	}
	return credentialpause.Evaluate(time.Now(), g.GrantedAt, g.LastUsedAt, g.PausedAt, g.ResumedAt, days), nil
}

func (r *Repo) requireGrantActive(ctx context.Context, userID, clientID string) error {
	status, err := r.GrantStatus(ctx, userID, clientID)
	if err != nil {
		return err
	}
	if status != "" {
		return credentialpause.ErrPaused
	}
	return nil
}

// AdminGrant is the all-users variant of Grant. UserID is the row's
// owner; the admin UI joins it against the users table to render
// owner name/email.
type AdminGrant struct {
	UserID     string
	ClientID   string
	ClientName string
	GrantedAt  time.Time
	LastUsedAt *time.Time
	TokenCount int
}

// ListAllGrants returns one row per active (user, client) pair across
// every user — the admin equivalent of ListGrantsByUser. Same active
// definition (≥1 non-revoked, non-expired token) and the same
// SQLite/Postgres timestamp parsing dance.
func (r *Repo) ListAllGrants(ctx context.Context) ([]AdminGrant, error) {
	type row struct {
		UserID     string
		ClientID   string
		ClientName string
		GrantedAt  string
		LastUsedAt *string
		TokenCount int
	}
	var rows []row
	err := r.db.WithContext(ctx).
		Table("oauth_tokens AS t").
		Select(`t.user_id              AS user_id,
		         t.client_id            AS client_id,
		         c.name                 AS client_name,
		         MIN(t.created_at)      AS granted_at,
		         `+grantLastUsed+`,
		         COUNT(*)               AS token_count`).
		Joins("JOIN oauth_clients c ON c.client_id = t.client_id").
		Where("t.revoked_at IS NULL AND t.expires_at > ?", time.Now()).
		Group("t.user_id, t.client_id, c.name").
		Order("MIN(t.created_at) DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]AdminGrant, len(rows))
	for i, x := range rows {
		grantedAt, _ := ParseAggregateTime(x.GrantedAt)
		var lastUsed *time.Time
		if x.LastUsedAt != nil {
			if t, ok := ParseAggregateTime(*x.LastUsedAt); ok {
				lastUsed = &t
			}
		}
		out[i] = AdminGrant{
			UserID:     x.UserID,
			ClientID:   x.ClientID,
			ClientName: x.ClientName,
			GrantedAt:  grantedAt,
			LastUsedAt: lastUsed,
			TokenCount: x.TokenCount,
		}
	}
	return out, nil
}
