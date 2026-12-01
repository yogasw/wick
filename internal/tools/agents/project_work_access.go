package agents

import (
	"context"

	"github.com/yogasw/wick/internal/entity"
)

// UserCanWorkInProject reports whether u may work inside projectID by the
// rule the sidebar and project pickers use: owned, granted per user
// ("owner:<id>" tag), shared by filter tag on /admin/projects, or ownerless
// for an admin. The workflow save gate asks it so a person who can open a
// project can also save a workflow node that runs in it.
func UserCanWorkInProject(ctx context.Context, u *entity.User, projectID string) bool {
	if u == nil || globalMgr == nil || projectID == "" {
		return false
	}
	return scopedProjectAccess(ctx, u).allowProject(projectID)
}
