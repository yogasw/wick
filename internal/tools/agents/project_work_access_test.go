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
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/tags"
)

// withProjectGrantWorld wires a fresh database, tag service, auth service
// and the project.GrantedTo hook, with one project owned by owner1.
func withProjectGrantWorld(t *testing.T) (context.Context, *gorm.DB, project.Project) {
	t.Helper()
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
	if err := db.AutoMigrate(&entity.User{}, &entity.Tag{}, &entity.ToolTag{}, &entity.UserTag{}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []entity.User{
		{ID: "owner1", Email: "owner@example.com", Name: "Owner", Approved: true},
		{ID: "member1", Email: "member@example.com", Name: "Member", Approved: true},
		{ID: "other1", Email: "other@example.com", Name: "Other", Approved: true},
		{ID: "pending1", Email: "pending@example.com", Name: "Pending"},
	} {
		u := u
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	resetGrants := func() { grantCache.Range(func(k, _ any) bool { grantCache.Delete(k); return true }) }
	prevDB, prevTags, prevAuth, prevGrant := globalDB, globalTagsSvc, globalAuth, project.GrantedTo
	globalDB, globalTagsSvc, globalAuth = db, tags.NewService(db), login.NewService(db, "")
	project.GrantedTo = ProjectGrantedTo
	resetGrants()
	t.Cleanup(func() {
		globalDB, globalTagsSvc, globalAuth, project.GrantedTo = prevDB, prevTags, prevAuth, prevGrant
		resetGrants()
	})
	seedTeamProject(t, "proj-a", "owner1")
	p, ok := globalMgr.Registry().Project("proj-a")
	if !ok {
		t.Fatal("project not seeded")
	}
	return context.Background(), db, p
}

func TestProjectGrantedToPerUserGrant(t *testing.T) {
	ctx, _, p := withProjectGrantWorld(t)
	member := project.Access{UserID: "member1"}
	if !project.CanAccess(p.Meta, project.Access{UserID: "owner1"}) {
		t.Fatal("owner works in own project")
	}
	if project.CanAccess(p.Meta, member) {
		t.Fatal("no grant, no access")
	}
	grantCache.Delete("member1")
	if err := globalTagsSvc.CreateResourceOwnerTag(ctx, "proj-a", "member1"); err != nil {
		t.Fatal(err)
	}
	if !project.CanAccess(p.Meta, member) {
		t.Fatal("a per-user grant must count for project.CanAccess")
	}
	if project.CanAccess(p.Meta, project.Access{UserID: "other1"}) {
		t.Fatal("a grant to one user must not open the project to others")
	}
	if ProjectGrantedTo("member1", "") || ProjectGrantedTo("", "proj-a") || ProjectGrantedTo("ghost", "proj-a") {
		t.Fatal("empty project, empty or unknown user must be refused")
	}
}

// A project shared by filter tag on /admin/projects (tool_tags on
// "/projects/<id>") admits an approved user carrying that tag, and only them.
func TestProjectGrantedToTagShare(t *testing.T) {
	_, db, p := withProjectGrantWorld(t)
	tag := entity.Tag{ID: "tag-team-a", Name: "team-a", IsFilter: true}
	if err := db.Create(&tag).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&entity.ToolTag{ToolPath: "/projects/proj-a", TagID: tag.ID},
		&entity.UserTag{UserID: "member1", TagID: tag.ID},
		&entity.UserTag{UserID: "pending1", TagID: tag.ID},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if !project.CanAccess(p.Meta, project.Access{UserID: "member1"}) {
		t.Fatal("an approved user carrying the project's share tag must get access")
	}
	if project.CanAccess(p.Meta, project.Access{UserID: "other1"}) {
		t.Fatal("a user without the share tag must stay out")
	}
	if project.CanAccess(p.Meta, project.Access{UserID: "pending1"}) {
		t.Fatal("an unapproved account must stay out even with the tag")
	}
}
