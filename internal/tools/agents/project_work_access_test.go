package agents

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/agents/project"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/tags"
)

func TestProjectGrantedToCountsForCanAccess(t *testing.T) {
	withTeamWorld(t)
	// A fresh database per run: -count=N reuses the test name, and a shared
	// in-memory DSN would keep the previous run's grant.
	dsn := fmt.Sprintf("file:%s_work_%d?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&entity.Tag{}, &entity.ToolTag{}, &entity.UserTag{}); err != nil {
		t.Fatal(err)
	}
	resetGrants := func() { grantCache.Range(func(k, _ any) bool { grantCache.Delete(k); return true }) }
	prev := globalTagsSvc
	globalTagsSvc = tags.NewService(db)
	resetGrants()
	t.Cleanup(func() { globalTagsSvc = prev; resetGrants() })
	seedTeamProject(t, "proj-a", "owner1")
	ctx := context.Background()
	prevGrant := project.GrantedTo
	project.GrantedTo = ProjectGrantedTo
	t.Cleanup(func() { project.GrantedTo = prevGrant })
	p, ok := globalMgr.Registry().Project("proj-a")
	if !ok {
		t.Fatal("project not seeded")
	}
	member := project.Access{UserID: "member1"}

	if !project.CanAccess(p.Meta, project.Access{UserID: "owner1"}) {
		t.Fatal("owner works in own project")
	}
	if project.CanAccess(p.Meta, member) {
		t.Fatal("no grant, no access")
	}
	resetGrants()
	if err := globalTagsSvc.CreateResourceOwnerTag(ctx, "proj-a", "member1"); err != nil {
		t.Fatal(err)
	}
	if !project.CanAccess(p.Meta, member) {
		t.Fatal("a per-user grant must count for project.CanAccess")
	}
	if ProjectGrantedTo("member1", "") || ProjectGrantedTo("", "proj-a") {
		t.Fatal("empty project or user must be refused")
	}
	if project.CanAccess(p.Meta, project.Access{UserID: "other1"}) {
		t.Fatal("a grant to one user must not open the project to others")
	}
}
