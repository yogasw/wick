package agents

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/tags"
)

func TestUserCanWorkInProject(t *testing.T) {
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

	if !UserCanWorkInProject(ctx, &entity.User{ID: "owner1"}, "proj-a") {
		t.Fatal("owner works in own project")
	}
	if UserCanWorkInProject(ctx, &entity.User{ID: "member1"}, "proj-a") {
		t.Fatal("no grant, no access")
	}
	resetGrants()
	if err := globalTagsSvc.CreateResourceOwnerTag(ctx, "proj-a", "member1"); err != nil {
		t.Fatal(err)
	}
	if !UserCanWorkInProject(ctx, &entity.User{ID: "member1"}, "proj-a") {
		t.Fatal("a per-user grant must let the member work in the project")
	}
	if UserCanWorkInProject(ctx, &entity.User{ID: "member1"}, "") || UserCanWorkInProject(ctx, nil, "proj-a") {
		t.Fatal("empty project or user must be refused")
	}
}
