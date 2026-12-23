package postgres

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/netboot"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"

	"github.com/glebarez/sqlite"
	"github.com/rs/zerolog/log"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Retain identity/presence until process exit, conservatively outliving SQL pools.
var sourceLifetimes = struct {
	sync.Mutex
	leases map[string]*sqlitelifecycle.Lease
}{leases: make(map[string]*sqlitelifecycle.Lease)}

func retainSourceLifetime(l *sqlitelifecycle.Lease) {
	if l == nil {
		return
	}
	sourceLifetimes.Lock()
	defer sourceLifetimes.Unlock()
	if sourceLifetimes.leases[l.Path()] != nil {
		l.Close()
		return
	}
	sourceLifetimes.leases[l.Path()] = l
}

func NewGORM(c config.Database) *gorm.DB {
	// Universal chokepoint before the first DNS lookup (DB connect): every
	// entry point and distribution reaches NewGORM, even paths that bypass main.
	netboot.Setup()

	var dialector gorm.Dialector
	var sourceLease *sqlitelifecycle.Lease

	if strings.HasPrefix(c.URL, "postgres://") || strings.HasPrefix(c.URL, "postgresql://") {
		dialector = postgres.Open(c.URL)
	} else {
		absPath, _ := filepath.Abs(c.URL)
		log.Info().Str("path", absPath).Msg("db: sqlite")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		var err error
		sourceLease, err = sqlitelifecycle.AcquireCoreIfProvisioned(ctx, c.URL)
		cancel()
		if err != nil {
			log.Fatal().Msg("SQLite source lifecycle unavailable")
		}
		dialector = sqlite.Open(c.URL)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		log.Fatal().Msgf("failed to opening db conn: %s", err.Error())
	}

	sqlDB, err := db.DB()
	if err != nil {
		log.Fatal().Msgf("failed to get db object: %s", err.Error())
	}

	if strings.HasPrefix(c.URL, "postgres") {
		sqlDB.SetMaxIdleConns(10)
		sqlDB.SetMaxOpenConns(100)
		sqlDB.SetConnMaxLifetime(time.Hour)

		// Retry queries that hit a stale cached plan (SQLSTATE 0A000).
		// Postgres-only: the error is specific to its plan cache, and
		// SQLite never reports it. See staleplan.go for why one retry
		// on the same connection is the right shape.
		wrapStalePlan(db)
	} else {
		// SQLite: WAL mode for concurrent tray + MCP stdio access,
		// busy_timeout so writers wait instead of returning SQLITE_BUSY.
		db.Exec("PRAGMA journal_mode=WAL")
		db.Exec("PRAGMA busy_timeout=5000")
		sqlDB.SetMaxOpenConns(1)
	}

	if sourceLease != nil {
		if err := sourceLease.Recheck(context.Background()); err != nil {
			log.Fatal().Msg("SQLite source identity changed during open")
		}
		retainSourceLifetime(sourceLease)
	}
	return db
}
