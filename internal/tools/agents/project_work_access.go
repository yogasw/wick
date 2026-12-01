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
func ProjectGrantedTo(userID, projectID string) bool {
	if userID == "" || projectID == "" || globalMgr == nil {
		return false
	}
	_, ok := cachedGrantSet(context.Background(), &entity.User{ID: userID})[projectID]
	return ok
}
