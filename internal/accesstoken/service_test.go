package accesstoken

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/credentialpause"
	"github.com/yogasw/wick/internal/entity"
)

func TestPauseResumeAndRevoke(t *testing.T) {
	ctx := context.Background()
	db := tokenTestDB(t)
	s := NewServiceFromDB(db)
	if err := db.Create(&entity.User{ID: "owner", Name: "Owner", Email: "owner@example.test"}).Error; err != nil {
		t.Fatal(err)
	}
	token, err := s.Issue(ctx, "owner", "client")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, "other", true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("other owner pause: %v", err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, "owner", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token.Token); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("authenticate paused token: %v", err)
	}
	rows, err := s.ListActive(ctx, "owner")
	if err != nil || len(rows) != 1 || rows[0].PausedAt == nil || rows[0].LastUsedAt != nil {
		t.Fatalf("paused token must remain listed without recording denied usage: %+v, %v", rows, err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, "owner", false); err != nil {
		t.Fatal(err)
	}
	if id, err := s.Authenticate(ctx, token.Token); err != nil || id != "owner" {
		t.Fatalf("authenticate resumed token: %q, %v", id, err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, "owner", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, token.Row.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, "owner", false); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("resume revoked token: %v", err)
	}
	if _, err := s.Authenticate(ctx, token.Token); !errors.Is(err, ErrInvalid) {
		t.Fatalf("revoked token should get the generic error: %v", err)
	}
}

func TestIdlePauseUsesProfilePolicyAndResumeCheckpoint(t *testing.T) {
	ctx := context.Background()
	db := tokenTestDB(t)
	s := NewServiceFromDB(db)
	owner := entity.User{ID: "owner", Name: "Owner", Email: "owner@example.test"}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	token, err := s.Issue(ctx, owner.ID, "inactive")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Model(token.Row).Update("created_at", time.Now().Add(-8*24*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token.Token); !errors.Is(err, credentialpause.ErrPaused) {
		t.Fatalf("expected default 7-day pause, got %v", err)
	}
	if err := s.SetPaused(ctx, token.Row.ID, owner.ID, false); err != nil {
		t.Fatal(err)
	}
	var resumed entity.PersonalAccessToken
	if err := db.First(&resumed, "id = ?", token.Row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if resumed.ResumedAt == nil || resumed.LastUsedAt != nil {
		t.Fatal("Resume must reset inactivity tracking without recording a use")
	}
	if _, err := s.Authenticate(ctx, token.Token); err != nil {
		t.Fatalf("resumed idle token: %v", err)
	}
	if err := db.Model(&owner).Update("credential_idle_days", 0).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(token.Row).Updates(map[string]any{"last_used_at": nil, "resumed_at": nil}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token.Token); err != nil {
		t.Fatalf("auto-pause disabled: %v", err)
	}
}

func tokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&entity.User{}, &entity.PersonalAccessToken{}); err != nil {
		t.Fatal(err)
	}
	return db
}
