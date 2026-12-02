package agents

import (
	"context"

	"github.com/yogasw/wick/internal/entity"
)

// ProjectGrantedTo reports whether userID was granted projectID beyond what
// the project's metadata says: a per-user "owner:<id>" tag or a filter-tag
// share on /admin/projects. It backs project.GrantedTo so every
// project.CanAccess caller agrees with the sidebar. No admin bypass here:
// the caller's own rule decides that.
//
// The account is read from the database: the tag-share check refuses an
// account it cannot see as approved, and the grant set is cached per user
// for the sidebar too, so a bare {ID} stand-in would both miss tag shares
// and leave a wrong set in that cache.
func ProjectGrantedTo(userID, projectID string) bool {
	if userID == "" || projectID == "" || globalMgr == nil || globalDB == nil {
		return false
	}
	ctx := context.Background()
	var u entity.User
	if err := globalDB.WithContext(ctx).Where("id = ?", userID).First(&u).Error; err != nil {
		return false
	}
	_, ok := cachedGrantSet(ctx, &u)[projectID]
	return ok
}
