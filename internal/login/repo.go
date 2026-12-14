package login

import (
	"context"
	"errors"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type repo struct {
	db *gorm.DB
}

func newRepo(db *gorm.DB) *repo {
	return &repo{db: db}
}

func (r *repo) markOwnerIfFirst(ctx context.Context, userID string) {
	var total int64
	r.db.WithContext(ctx).Model(&entity.User{}).Count(&total)
	if total == 1 {
		r.db.WithContext(ctx).Model(&entity.User{}).Where("id = ?", userID).Update("is_owner", true)
	}
}

func (r *repo) UpsertUser(ctx context.Context, email, name, avatar string, adminEmails map[string]bool) (*entity.User, error) {
	var u entity.User
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&u).Error

	if errors.Is(err, gorm.ErrRecordNotFound) {
		role := entity.RoleUser
		approved := false
		if adminEmails[email] {
			role = entity.RoleAdmin
			approved = true
		}
		u = entity.User{Email: email, Name: name, Avatar: avatar, Role: role, Approved: approved}
		if err := r.db.WithContext(ctx).Create(&u).Error; err != nil {
			return nil, err
		}
		r.markOwnerIfFirst(ctx, u.ID)
		return &u, nil
	}
	if err != nil {
		return nil, err
	}

	updates := map[string]any{"name": name, "avatar": avatar}
	if adminEmails[email] && u.Role != entity.RoleAdmin {
		updates["role"] = entity.RoleAdmin
		updates["approved"] = true
	}
	if err := r.db.WithContext(ctx).Model(&u).Updates(updates).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// ErrRegistrationClosed is returned by UpsertSSOUser when the email has no
// account and the provider does not create new ones.
var ErrRegistrationClosed = errors.New("registration is closed")

// UpsertSSOUser is UpsertUser for a provider sign-in that carries a signup
// policy. allowCreate=false refuses an email with no account. autoApprove
// approves a new account at once, and approves an existing pending one on
// its next sign-in. The role still comes only from adminEmails: an
// auto-approved account is a plain user.
func (r *repo) UpsertSSOUser(ctx context.Context, email, name, avatar string, adminEmails map[string]bool, allowCreate, autoApprove bool, tagIDs []string) (*entity.User, error) {
	var u entity.User
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) && !allowCreate && !adminEmails[email] {
		return nil, ErrRegistrationClosed
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	out, err := r.UpsertUser(ctx, email, name, avatar, adminEmails)
	if err != nil {
		return nil, err
	}
	if autoApprove && !out.Approved {
		if err := r.db.WithContext(ctx).Model(out).Update("approved", true).Error; err != nil {
			return nil, err
		}
		out.Approved = true
		if err := r.AddUserTags(ctx, out.ID, tagIDs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ErrEmailExists is returned by CreateUserWithPassword when a user with
// the requested email already exists. Admin-initiated creation must fail
// loudly on a duplicate rather than silently overwrite the existing row
// (which is what UpsertUser does for the SSO/OAuth login path).
var ErrEmailExists = errors.New("a user with that email already exists")

// CreateUserWithPassword inserts a brand-new user with a pre-hashed
// password. Unlike UpsertUser it refuses to touch an existing row,
// returning ErrEmailExists instead. Role follows the same adminEmails
// rule as UpsertUser, but the account is always created Approved — an
// admin explicitly provisioned it, so it needs no second approval step.
func (r *repo) CreateUserWithPassword(ctx context.Context, email, name, passwordHash string, adminEmails map[string]bool) (*entity.User, error) {
	var existing entity.User
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&existing).Error
	if err == nil {
		return nil, ErrEmailExists
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	role := entity.RoleUser
	if adminEmails[email] {
		role = entity.RoleAdmin
	}
	u := entity.User{
		Email:        email,
		Name:         name,
		Role:         role,
		Approved:     true,
		PasswordHash: passwordHash,
	}
	if err := r.db.WithContext(ctx).Create(&u).Error; err != nil {
		return nil, err
	}
	r.markOwnerIfFirst(ctx, u.ID)
	return &u, nil
}

// CreateChannelUser creates an UNAPPROVED account for an identity that
// arrived over a chat channel (Slack, …).
//
// Deliberately not CreateUserWithPassword:
//
//   - Approved is false. The channel reported an email; it did not prove the
//     sender owns it, and workspace membership is not the same claim as a
//     wick registration. An admin approving the row is what makes it one.
//   - The role is ALWAYS RoleUser, even when the email appears in
//     adminEmails. Admin has to come from a path that proves control of the
//     address, otherwise anyone who can post as that email in a workspace
//     inherits it.
//   - No password is set, so the account cannot be signed into directly; the
//     admin's invite / reset flow issues credentials.
//
// source names the channel that vouched for the identity. It is logged rather
// than stored: entity.User has no provenance column, and adding one for a log
// line would mean a migration this does not need.
func (r *repo) CreateChannelUser(ctx context.Context, email, name, source string) (*entity.User, error) {
	var existing entity.User
	err := r.db.WithContext(ctx).Where("email = ?", email).First(&existing).Error
	if err == nil {
		return &existing, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	u := entity.User{
		Email:    email,
		Name:     name,
		Role:     entity.RoleUser,
		Approved: false,
	}
	if err := r.db.WithContext(ctx).Create(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// ApproveUser marks one account approved. Returns false when it was already
// approved (or does not exist), so a caller announces only a real change.
func (r *repo) ApproveUser(ctx context.Context, id string) (bool, error) {
	res := r.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ? AND approved = ?", id, false).
		Update("approved", true)
	return res.RowsAffected > 0, res.Error
}

// AddUserTags gives an account the listed tags on top of the ones it has.
// Ids that name no tag, or a system tag, are skipped: the list comes from a
// setting that can outlive a deleted tag, and system tags are owned by the
// role, never handed out.
func (r *repo) AddUserTags(ctx context.Context, userID string, tagIDs []string) error {
	if userID == "" || len(tagIDs) == 0 {
		return nil
	}
	var valid []string
	if err := r.db.WithContext(ctx).Model(&entity.Tag{}).
		Where("id IN ? AND is_system = ?", tagIDs, false).
		Pluck("id", &valid).Error; err != nil {
		return err
	}
	for _, id := range valid {
		ut := entity.UserTag{UserID: userID, TagID: id}
		if err := r.db.WithContext(ctx).Where(ut).FirstOrCreate(&ut).Error; err != nil {
			return err
		}
	}
	return nil
}

func (r *repo) ListApprovedAdmins(ctx context.Context) ([]*entity.User, error) {
	var users []*entity.User
	err := r.db.WithContext(ctx).
		Where("approved = ? AND (role = ? OR is_owner = ?)", true, entity.RoleAdmin, true).
		Order("created_at asc").
		Find(&users).Error
	return users, err
}

func (r *repo) GetUserByEmail(ctx context.Context, email string) (*entity.User, error) {
	var u entity.User
	if err := r.db.WithContext(ctx).Where("email = ?", email).First(&u).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *repo) GetUserByID(ctx context.Context, id string) (*entity.User, error) {
	var u entity.User
	if err := r.db.WithContext(ctx).First(&u, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &u, nil
}

// GetUsersByIDs loads every user whose id is in ids in one query. Ids
// with no row are simply absent; an empty ids slice skips the DB.
func (r *repo) GetUsersByIDs(ctx context.Context, ids []string) ([]*entity.User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var users []*entity.User
	err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&users).Error
	return users, err
}

func (r *repo) SetMetadata(ctx context.Context, userID string, meta entity.UserMetadata) error {
	return r.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ?", userID).
		Update("metadata", meta).Error
}

// UpdateMetadata applies fn to the user's current metadata and saves the
// result in one transaction, so two concurrent writers cannot overwrite
// each other's change the way a GetUserByID + SetMetadata pair can. On
// Postgres the read takes a row lock (SELECT … FOR UPDATE); sqlite has no
// row locks but serializes write transactions, so the lock clause is
// skipped there. An error from fn aborts without writing. Returns the
// metadata as saved.
func (r *repo) UpdateMetadata(ctx context.Context, userID string, fn func(*entity.UserMetadata) error) (entity.UserMetadata, error) {
	var saved entity.UserMetadata
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := tx
		if tx.Dialector != nil && tx.Dialector.Name() == "postgres" {
			q = tx.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var u entity.User
		if err := q.Where("id = ?", userID).First(&u).Error; err != nil {
			return err
		}
		meta := u.Metadata
		if err := fn(&meta); err != nil {
			return err
		}
		if err := tx.Model(&entity.User{}).Where("id = ?", userID).Update("metadata", meta).Error; err != nil {
			return err
		}
		saved = meta
		return nil
	})
	return saved, err
}

func (r *repo) SetPasswordHash(ctx context.Context, userID, hash string) error {
	return r.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ?", userID).
		Update("password_hash", hash).Error
}

// SetEmail rewrites the email column. Returns the underlying gorm
// error verbatim — UNIQUE-constraint violations bubble up so callers
// can recognise "already taken" via gorm.ErrDuplicatedKey.
func (r *repo) SetEmail(ctx context.Context, userID, email string) error {
	return r.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ?", userID).
		Update("email", email).Error
}

// CountAdmins returns how many users carry the admin role. Used by
// the first-boot admin seed to decide whether the default admin
// should be created.
func (r *repo) CountAdmins(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&entity.User{}).
		Where("role = ?", entity.RoleAdmin).
		Count(&n).Error
	return n, err
}

// FirstAdmin returns the oldest admin user. Used by stdio MCP to bind
// the synthetic local context to a real admin identity so wick_enc_
// tokens minted in stdio decrypt under the same user that owns the
// session in the web UI.
func (r *repo) FirstAdmin(ctx context.Context) (*entity.User, error) {
	var u entity.User
	err := r.db.WithContext(ctx).
		Where("role = ?", entity.RoleAdmin).
		Order("created_at ASC").
		First(&u).Error
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// GetToolPerm returns the per-tool permission row, falling back to
// (fallback, false, "") when no row exists. owner is the installer of a
// personal plugin tool (ToolPermission.OwnerUserID).
func (r *repo) GetToolPerm(ctx context.Context, toolPath string, fallback entity.ToolVisibility) (vis entity.ToolVisibility, disabled bool, owner string) {
	var p entity.ToolPermission
	if err := r.db.WithContext(ctx).First(&p, "tool_path = ?", toolPath).Error; err != nil {
		return fallback, false, ""
	}
	return p.Visibility, p.Disabled, p.OwnerUserID
}

// GetUserFilterTagIDs returns the tag IDs of all filter-type tags assigned to a user.
// Called once at login and embedded in the encrypted session cookie.
func (r *repo) GetUserFilterTagIDs(ctx context.Context, userID string) []string {
	var ids []string
	r.db.WithContext(ctx).
		Table("user_tags").
		Joins("JOIN tags ON tags.id = user_tags.tag_id").
		Where("user_tags.user_id = ? AND tags.is_filter = ?", userID, true).
		Pluck("user_tags.tag_id", &ids)
	return ids
}

// GetToolFilterTagIDs returns the tag IDs that restrict access to a tool.
// An empty result means the tool has no tag restriction.
func (r *repo) GetToolFilterTagIDs(ctx context.Context, toolPath string) []string {
	var ids []string
	r.db.WithContext(ctx).
		Table("tool_tags").
		Joins("JOIN tags ON tags.id = tool_tags.tag_id").
		Where("tool_tags.tool_path = ? AND tags.is_filter = ?", toolPath, true).
		Pluck("tool_tags.tag_id", &ids)
	return ids
}
