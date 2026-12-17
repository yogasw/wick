package enc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pqwrap"
)

func TestBootMigration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "upgrade.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.AutoMigrate(&entity.Config{}, &entity.ConnectorAccount{}, &entity.AgentChannel{},
		&entity.Workflow{}, &entity.PluginSource{}, &entity.ConnectorRun{}, &entity.CredentialRequest{},
		&entity.CustomConnectorMCPServer{}); err != nil {
		t.Fatal(err)
	}
	legacy := newTestService(t)
	legacy.pq = pqwrap.Protector{}
	old, err := legacy.EncryptMaster("old secret")
	if err != nil {
		t.Fatal(err)
	}
	user, err := legacy.EncryptValue("per-user", "alice")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 70 {
		row := entity.Config{Owner: fmt.Sprintf("connector-%02d", i), Key: "token", Value: old, IsSecret: true}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&entity.AgentChannel{ID: "c", Config: `{"key":"` + old + `","n":9876543210123456789}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.ConnectorRun{ID: "r", UserID: "alice", RequestJSON: user}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&entity.CredentialRequest{ID: "cred", Values: old}).Error; err != nil {
		t.Fatal(err)
	}
	s, err := NewForDB(testKey, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateStored(db); err != nil {
		t.Fatal(err)
	}
	var rows []entity.Config
	if err := db.Find(&rows).Error; err != nil || len(rows) != 70 {
		t.Fatal("missing rows", err)
	}
	for _, row := range rows {
		if plain, err := s.DecryptMaster(row.Value); row.Value == old || err != nil || plain != "old secret" {
			t.Fatal("migration failed", err)
		}
		if _, err := legacy.DecryptMaster(row.Value); err == nil {
			t.Fatal("master alone could open migrated value")
		}
	}
	var run entity.ConnectorRun
	if err := db.First(&run).Error; err != nil || run.RequestJSON == user {
		t.Fatal("history unchanged", err)
	}
	if got, err := s.DecryptValue(run.RequestJSON, "alice"); err != nil || got != "per-user" {
		t.Fatal("user read failed", err)
	}
	if _, err := s.DecryptValue(run.RequestJSON, "bob"); err == nil {
		t.Fatal("cross-user replay")
	}
	var ch entity.AgentChannel
	if err := db.First(&ch).Error; err != nil || strings.Contains(ch.Config, old) || !strings.Contains(ch.Config, "9876543210123456789") {
		t.Fatal("unexpected JSON migration", err)
	}
	var req entity.CredentialRequest
	if err := db.First(&req).Error; err != nil || req.Values == old {
		t.Fatal("credential migration failed", err)
	}
	if err := s.MigrateStored(db); err != nil {
		t.Fatal(err)
	}
	var after entity.Config
	if err := db.First(&after, "owner = ?", rows[0].Owner).Error; err != nil || after.Value != rows[0].Value {
		t.Fatal("second boot changed protected data", err)
	}
}

func TestBootFiles(t *testing.T) {
	dir := t.TempDir()
	legacy := newTestService(t)
	legacy.pq = pqwrap.Protector{}
	token, err := legacy.EncryptMaster("workspace")
	if err != nil {
		t.Fatal(err)
	}
	files := []string{
		"config.json", "providers/configs/test-one.json",
		"agents/sessions/first/workspace.json",
		"agents/sessions/first/subagents/child/workspace.json",
		"agents/sessions/first/message.json",
	}
	for _, name := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"value":"`+token+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := newTestService(t)
	first := map[string]string{}
	for range 2 {
		if err := s.MigrateFiles(dir); err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			value := storedToken.FindString(string(data))
			if (value == token) != strings.HasSuffix(name, "message.json") {
				t.Fatal("incorrect file selection", name)
			}
			if plain, err := s.DecryptMaster(value); err != nil || plain != "workspace" {
				t.Fatal("file migration failed", name, err)
			}
			if prev, ok := first[name]; ok && prev != value {
				t.Fatal("second boot changed file", name)
			}
			first[name] = value
		}
	}
}

func TestMigrationPreservesOnlyValidLocks(t *testing.T) {
	legacy := newTestService(t)
	legacy.pq = pqwrap.Protector{}
	token, err := legacy.EncryptMaster("value")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "wick-session-lock\x00sw_1\x00secret\x00"
	seal, err := legacy.EncryptMaster(prefix + token)
	if err != nil {
		t.Fatal(err)
	}
	before := fmt.Sprintf(`{"instances":[{"id":"sw_1","config":{"secret":"%s","other":"%s"},"lock_seals":{"secret":"%s","other":"%s"}}]}`, token, token, seal, seal)
	s := newTestService(t)
	var skipped int
	next, err := s.upgradeText(before, "", &skipped)
	if err != nil {
		t.Fatal(err)
	}
	next, err = s.updateLockSeals([]byte(before), next)
	if err != nil {
		t.Fatal(err)
	}
	var ws workspaceSecrets
	if err := json.Unmarshal([]byte(next), &ws); err != nil {
		t.Fatal(err)
	}
	inst := ws.Instances[0]
	if got, err := s.DecryptMaster(inst.Seals["secret"]); err != nil || got != prefix+inst.Config["secret"] {
		t.Fatal("valid seal lost", err)
	}
	if got, err := s.DecryptMaster(inst.Seals["other"]); err != nil || got != prefix+token {
		t.Fatal("replayed seal changed", err)
	}
}

// One odd file (a symlinked config, a session folder whose workspace.json is
// not a file, unparsable JSON) must not stop boot or the rest of the scan.
func TestBootFilesSkipsOddFilesWithoutFailing(t *testing.T) {
	dir := t.TempDir()
	legacy := newTestService(t)
	legacy.pq = pqwrap.Protector{}
	token, err := legacy.EncryptMaster("workspace")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"value":"` + token + `"}`)
	write := func(name string, data []byte) {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("real-config.json", body)
	if err := os.Symlink(filepath.Join(dir, "real-config.json"), filepath.Join(dir, "config.json")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents/sessions/odd/workspace.json"), 0700); err != nil {
		t.Fatal(err)
	}
	write("agents/sessions/broken/workspace.json", []byte(`{"instances":[`+`"`+token+`"`))
	write("agents/sessions/good/workspace.json", body)
	write("providers/configs/p.json", body)

	s := newTestService(t)
	if err := s.MigrateFiles(dir); err != nil {
		t.Fatal("odd files must be skipped, not fatal:", err)
	}
	for _, name := range []string{"agents/sessions/good/workspace.json", "providers/configs/p.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), token) {
			t.Fatal("file after an odd one was not migrated", name)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "real-config.json")); !strings.Contains(string(data), token) {
		t.Fatal("symlink target must never be rewritten")
	}
}

func TestLockSealMustBeUnique(t *testing.T) {
	legacy := newTestService(t)
	legacy.pq = pqwrap.Protector{}
	token, err := legacy.EncryptMaster("value")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "wick-session-lock\x00sw_1\x00secret\x00"
	seal, err := legacy.EncryptMaster(prefix + token)
	if err != nil {
		t.Fatal(err)
	}
	s := newTestService(t)
	before := fmt.Sprintf(`{"instances":[{"id":"sw_1","config":{"secret":"%s"},"lock_seals":{"secret":"%s"}}]}`, token, seal)
	var skipped int
	next, err := s.upgradeText(before, "", &skipped)
	if err != nil {
		t.Fatal(err)
	}
	var ws workspaceSecrets
	if err := json.Unmarshal([]byte(next), &ws); err != nil {
		t.Fatal(err)
	}
	// A second field carrying the exact sealed text must not be rewritten.
	dup := strings.Replace(next, `"instances"`, `"note":"`+ws.Instances[0].Seals["secret"]+`","instances"`, 1)
	if _, err := s.updateLockSeals([]byte(before), dup); err == nil {
		t.Fatal("duplicate seal text must be refused, not replaced everywhere")
	}
}
