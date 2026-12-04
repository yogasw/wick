package source

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/entity"
)

// ClaimTool makes a newly installed tool plugin personal to the person
// who installed it (who = their email or user id): only they see it on
// home until an admin shares it with filter tags. It is a no-op when the
// tool already has a permission row (an update, or a tool an admin set
// up before), and when who matches no user (the CLI without --owner, an
// auto-update), so an existing shared tool never turns personal.
// Reports whether the tool was claimed.
func ClaimTool(db *gorm.DB, key, who string) (bool, error) {
	if db == nil || key == "" || who == "" {
		return false, nil
	}
	var u entity.User
	if err := db.Where("email = ?", who).Or("id = ?", who).First(&u).Error; err != nil {
		return false, nil
	}
	perm := entity.ToolPermission{
		ToolPath:    "/tools/" + key,
		Visibility:  entity.VisibilityPrivate,
		OwnerUserID: u.ID,
		UpdatedAt:   time.Now(),
	}
	res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&perm)
	return res.Error == nil && res.RowsAffected == 1, res.Error
}
