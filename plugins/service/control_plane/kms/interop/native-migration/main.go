// Synthetic detached migration fixture; never point at production data.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pqwrap"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const fixtureValue = "detached synthetic core connector credential"
const fixtureKey = "native_migration_fixture"

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func openDB(path string) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	check(err)
	return db
}

func seedCore(dir string) {
	check(os.MkdirAll(dir, 0700))
	db := openDB(filepath.Join(dir, "core.db"))
	check(db.AutoMigrate(&entity.Config{}))
	cfg := configs.NewService(db)
	check(cfg.Bootstrap(context.Background(), entity.Config{Key: fixtureKey, IsSecret: true}))
	e, err := enc.NewForDB(cfg.EncryptionKey(), db)
	check(err)
	cfg.SetEncryptor(e)
	check(cfg.Set(context.Background(), fixtureKey, fixtureValue))
	var row entity.Config
	check(db.Where("owner = '' AND key = ?", fixtureKey).First(&row).Error)
	if !enc.IsMasterToken(row.Value) || row.Value == fixtureValue {
		panic("core fixture not encrypted")
	}
	sql, err := db.DB()
	check(err)
	check(sql.Close())
	check(os.Chmod(filepath.Join(dir, "core.db"), 0600))
}

func sanitize(path string) {
	db := openDB(path)
	var master entity.Config
	check(db.Where("owner = '' AND key = 'encryption_key'").First(&master).Error)
	key := []byte(master.Value)
	defer clear(key)
	check(db.Exec("DELETE FROM configs WHERE owner = '' AND key = 'encryption_key'").Error)
	check(db.Exec("VACUUM").Error)
	sql, err := db.DB()
	check(err)
	check(sql.Close())
	body, err := os.ReadFile(path)
	check(err)
	if bytes.Contains(body, key) {
		panic("managed master persisted in detached image")
	}
}

func verifyCore(path string, locked bool) {
	if locked {
		if _, err := pqwrap.Load(); !errors.Is(err, pqwrap.ErrRemoteLocked) {
			panic("revoked boot did not fail closed")
		}
		return
	}
	_, err := pqwrap.Load()
	check(err)
	db := openDB(path)
	cfg := configs.NewService(db)
	check(cfg.Bootstrap(context.Background(), entity.Config{Key: fixtureKey, IsSecret: true}))
	e, err := enc.NewForDB(cfg.EncryptionKey(), db)
	check(err)
	cfg.SetEncryptor(e)
	if cfg.Get(fixtureKey) != fixtureValue {
		panic("existing core credential failed decrypt")
	}
	var row entity.Config
	check(db.Where("owner = '' AND key = ?", fixtureKey).First(&row).Error)
	if !enc.IsMasterToken(row.Value) || row.Value == fixtureValue {
		panic("core credential plaintext persisted")
	}
	if pqwrap.RemoteRequired() && cfg.EncryptionKey() != "" {
		panic("managed key exposed in config")
	}
	sql, err := db.DB()
	check(err)
	check(sql.Close())
}

// A test-only transport adapter for the existing native bootstrap helper.
// The synthetic runner holds the fixture signing key and drives the actual
// private Workerd request/release endpoints. No material is returned on disk.
func releaseBridge(args []string) {
	flags := map[string]string{}
	for len(args) >= 2 {
		flags[args[0]] = args[1]
		args = args[2:]
	}
	raw, err := os.ReadFile(flags["--state"])
	check(err)
	endpoint := string(raw)
	if !strings.HasPrefix(endpoint, "http://127.0.0.1:") {
		panic("fixture endpoint must be local")
	}
	client := http.Client{Timeout: 30 * time.Second}
	res, err := client.Post(endpoint, "text/plain", strings.NewReader(flags["--scope"]+"\n"+flags["--session-public"]))
	check(err)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	_, err = io.Copy(os.Stdout, io.LimitReader(res.Body, 8193))
	check(err)
}

func main() {
	if len(os.Args) < 2 {
		panic("fixture command required")
	}
	switch os.Args[1] {
	case "seed":
		seedCore(os.Args[2])
	case "sanitize":
		sanitize(os.Args[2])
	case "verify":
		verifyCore(os.Args[2], false)
	case "locked":
		verifyCore("", true)
	case "prepare":
		cmd := pqwrap.Command()
		cmd.SetArgs([]string{"prepare-workspace-registration", os.Args[2], os.Args[3]})
		check(cmd.Execute())
	case "node":
		if os.Args[2] != "kms-unlock" {
			panic("invalid bridge operation")
		}
		releaseBridge(os.Args[3:])
		return
	default:
		panic("unknown fixture command")
	}
	fmt.Println("PASS native core " + os.Args[1])
}
