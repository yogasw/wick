package entity

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	pkgentity "github.com/yogasw/wick/pkg/entity"
)

// ToolVisibility is re-exported from pkg/entity so existing callers
// continue to work after the public contract moved out of internal.
type ToolVisibility = pkgentity.ToolVisibility

const (
	VisibilityPublic  = pkgentity.VisibilityPublic
	VisibilityPrivate = pkgentity.VisibilityPrivate
)

// ToolPermission stores the per-tool visibility override set by an admin.
// If no row exists for a tool path the code falls back to the tool's
// declared default visibility.
type ToolPermission struct {
	ToolPath   string         `gorm:"primaryKey;type:varchar(255)"`
	Visibility ToolVisibility `gorm:"type:varchar(50);default:'private'"`
	// Disabled hides the tool from every user (including admins) and makes
	// direct hits to /tools/{slug}/* return 404. Admins re-enable from
	// /admin/tools.
	Disabled bool `gorm:"default:false"`
	// OwnerUserID is the person who installed the tool as a plugin. While
	// set, the tool is personal: only the owner sees it, until an admin
	// shares it with filter tags (then tag holders see it too) or makes
	// it public. Empty for built-in tools and tools shared the old way.
	OwnerUserID string `gorm:"type:varchar(36);default:''"`
	UpdatedAt   time.Time
}

// Tag is a first-class label that can be attached to users and tools.
// Renaming a Tag propagates automatically because associations store
// TagID, not the name.
//
// A Tag has two orthogonal-but-combinable purposes:
//   - Access filter: when IsFilter is true and the tag is attached to a
//     Private tool, only users who carry the same tag may access it.
//     Tool-tags without IsFilter are purely cosmetic for access (they
//     don't restrict who can enter).
//   - Group on home: when IsGroup is true, tools carrying the tag are
//     rendered together on the home page under Name. A tool with
//     multiple group tags appears in each group.
//
// A tag can set any combination of IsGroup and IsFilter independently.
//
// IsSystem marks a tag as code-owned: it can only be assigned to
// tool/job/connector entities by code (via DefaultTags seeding), never
// by an admin from the UI to a user. The intent is to gate built-in
// maintenance items (e.g. the connector-runs-purge job) behind a tag
// no end user can carry — combined with IsFilter=true, this hides the
// item from /manager/* for everyone except admin (who bypasses the
// tag-filter rule wholesale).
type Tag struct {
	ID          string `gorm:"type:varchar(36);primaryKey"`
	Name        string `gorm:"uniqueIndex;type:varchar(100);not null"`
	Description string `gorm:"type:varchar(500)"`
	IsGroup     bool   `gorm:"default:false"`
	IsFilter    bool   `gorm:"default:false"`
	IsSystem    bool   `gorm:"default:false"`
	SortOrder   int    `gorm:"default:0"`
	CreatedAt   time.Time
	DisplayName string `gorm:"-"`
}

func (t *Tag) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = uuid.NewString()
	}
	return nil
}

// ToolTag links a tool to a Tag. When a tool is Private and at least one
// ToolTag exists, only users carrying one of those tags may access it.
type ToolTag struct {
	ToolPath string `gorm:"primaryKey;type:varchar(255)"`
	TagID    string `gorm:"primaryKey;type:varchar(36);index"`
}

// UserTag assigns a Tag to a user. Only approved users may carry tags.
type UserTag struct {
	UserID string `gorm:"primaryKey;type:uuid"`
	TagID  string `gorm:"primaryKey;type:varchar(36);index"`
}
