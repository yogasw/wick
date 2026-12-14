package tags

import (
	"context"
	"strings"

	"github.com/yogasw/wick/internal/entity"

	"gorm.io/gorm"
)

type repo struct {
	db *gorm.DB
}

func newRepo(db *gorm.DB) *repo {
	return &repo{db: db}
}

// ListGroupTags returns tags flagged as groups, ordered by sort_order then name.
func (r *repo) ListGroupTags(ctx context.Context) ([]*entity.Tag, error) {
	var tags []*entity.Tag
	err := r.db.WithContext(ctx).
		Where("is_group = ?", true).
		Order("sort_order asc, name asc").
		Find(&tags).Error
	return tags, err
}

// ListToolTags returns every ToolTag row whose tool_path is in toolPaths.
func (r *repo) ListToolTags(ctx context.Context, toolPaths []string) ([]entity.ToolTag, error) {
	var rows []entity.ToolTag
	if err := r.db.WithContext(ctx).
		Where("tool_path IN ?", toolPaths).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListAllTags returns every tag row.
func (r *repo) ListAllTags(ctx context.Context) ([]*entity.Tag, error) {
	var tags []*entity.Tag
	err := r.db.WithContext(ctx).Find(&tags).Error
	return tags, err
}

// ListLinkedToolPaths returns every tool_path that has at least one tool_tag row.
func (r *repo) ListLinkedToolPaths(ctx context.Context) ([]string, error) {
	var paths []string
	err := r.db.WithContext(ctx).Model(&entity.ToolTag{}).Distinct("tool_path").Pluck("tool_path", &paths).Error
	return paths, err
}

// GetTagByName returns the tag with the given name, or gorm.ErrRecordNotFound.
func (r *repo) GetTagByName(ctx context.Context, name string) (*entity.Tag, error) {
	var t entity.Tag
	if err := r.db.WithContext(ctx).Where("name = ?", name).First(&t).Error; err != nil {
		return nil, err
	}
	return &t, nil
}

// CreateTag inserts a new tag row.
func (r *repo) CreateTag(ctx context.Context, t *entity.Tag) error {
	return r.db.WithContext(ctx).Create(t).Error
}

// SetIsSystem flips the IsSystem flag on an existing tag. Used by
// EnsureToolDefaultTags to backfill the flag on rows that pre-date
// the IsSystem schema — see that function for the rationale.
func (r *repo) SetIsSystem(ctx context.Context, tagID string, isSystem bool) error {
	return r.db.WithContext(ctx).Model(&entity.Tag{}).
		Where("id = ?", tagID).
		Update("is_system", isSystem).Error
}

// HasToolTags reports whether the tool_path already has any tool_tag rows.
func (r *repo) HasToolTags(ctx context.Context, toolPath string) (bool, error) {
	var count int64
	if err := r.db.WithContext(ctx).Model(&entity.ToolTag{}).
		Where("tool_path = ?", toolPath).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// TagsByIDs returns the tags whose ids are in ids, in arbitrary order.
// An empty ids slice yields an empty result without hitting the DB.
func (r *repo) TagsByIDs(ctx context.Context, ids []string) ([]*entity.Tag, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var tags []*entity.Tag
	err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&tags).Error
	return tags, err
}

// LinkToolTag creates a tool_tag row, ignoring duplicates.
func (r *repo) LinkToolTag(ctx context.Context, toolPath, tagID string) error {
	link := entity.ToolTag{ToolPath: toolPath, TagID: tagID}
	return r.db.WithContext(ctx).
		Where("tool_path = ? AND tag_id = ?", toolPath, tagID).
		FirstOrCreate(&link).Error
}

// UnlinkToolTag removes one tool_tag row; a missing row is not an error.
func (r *repo) UnlinkToolTag(ctx context.Context, toolPath, tagID string) error {
	return r.db.WithContext(ctx).
		Where("tool_path = ? AND tag_id = ?", toolPath, tagID).
		Delete(&entity.ToolTag{}).Error
}

// ToolHasTag reports whether toolPath is linked to tagID.
func (r *repo) ToolHasTag(ctx context.Context, toolPath, tagID string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&entity.ToolTag{}).
		Where("tool_path = ? AND tag_id = ?", toolPath, tagID).
		Count(&count).Error
	return count > 0, err
}

// DeleteTag hard-deletes a tag row plus all ToolTag and UserTag rows that
// reference it. Used for owner tag cleanup when a connector instance is deleted.
func (r *repo) DeleteTag(ctx context.Context, tagID string) error {
	if err := r.db.WithContext(ctx).Where("tag_id = ?", tagID).Delete(&entity.ToolTag{}).Error; err != nil {
		return err
	}
	if err := r.db.WithContext(ctx).Where("tag_id = ?", tagID).Delete(&entity.UserTag{}).Error; err != nil {
		return err
	}
	return r.db.WithContext(ctx).Where("id = ?", tagID).Delete(&entity.Tag{}).Error
}

// LinkUserTag creates a user_tag row, ignoring duplicates.
func (r *repo) LinkUserTag(ctx context.Context, userID, tagID string) error {
	link := entity.UserTag{UserID: userID, TagID: tagID}
	return r.db.WithContext(ctx).
		Where("user_id = ? AND tag_id = ?", userID, tagID).
		FirstOrCreate(&link).Error
}

// GetTagByNameLike returns the first tag whose name equals name, or nil when not found.
func (r *repo) GetTagByNameExact(ctx context.Context, name string) (*entity.Tag, error) {
	var t entity.Tag
	err := r.db.WithContext(ctx).Where("name = ?", name).First(&t).Error
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// OwnedResourceIDs returns the resource IDs from every "owner:<id>" tag the
// user carries, in a single JOIN query. Used to filter session/project lists
// by access without an N+1 GetTagByNameExact/UserCarriesTag per resource.
func (r *repo) OwnedResourceIDs(ctx context.Context, userID string) ([]string, error) {
	var names []string
	err := r.db.WithContext(ctx).
		Model(&entity.Tag{}).
		Joins("JOIN user_tags ON user_tags.tag_id = tags.id").
		Where("user_tags.user_id = ? AND tags.name LIKE ?", userID, "owner:%").
		Pluck("tags.name", &names).Error
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(names))
	for _, n := range names {
		ids = append(ids, strings.TrimPrefix(n, "owner:"))
	}
	return ids, nil
}

// UserCarriesTag reports whether the user has the given tag linked via UserTag.
func (r *repo) UserCarriesTag(ctx context.Context, userID, tagID string) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&entity.UserTag{}).
		Where("user_id = ? AND tag_id = ?", userID, tagID).
		Count(&count).Error
	return count > 0, err
}

// SyncSystemTagsForAllAdmins ensures every admin user carries every
// IsSystem tag. Idempotent — duplicate (user, tag) pairs are skipped
// via FirstOrCreate. Called from boot to backfill admins that pre-date
// the System-tag schema; per-user role changes after boot use the
// inline sync in admin.Repo.SetRole.
func (r *repo) SyncSystemTagsForAllAdmins(ctx context.Context) error {
	var systemTagIDs []string
	if err := r.db.WithContext(ctx).Model(&entity.Tag{}).
		Where("is_system = ?", true).
		Pluck("id", &systemTagIDs).Error; err != nil {
		return err
	}
	if len(systemTagIDs) == 0 {
		return nil
	}
	var adminIDs []string
	if err := r.db.WithContext(ctx).Model(&entity.User{}).
		Where("role = ?", entity.RoleAdmin).
		Pluck("id", &adminIDs).Error; err != nil {
		return err
	}
	for _, uid := range adminIDs {
		for _, tid := range systemTagIDs {
			link := entity.UserTag{UserID: uid, TagID: tid}
			if err := r.db.WithContext(ctx).
				Where("user_id = ? AND tag_id = ?", uid, tid).
				FirstOrCreate(&link).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
