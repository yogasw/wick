package worker

import (
	"context"
	"time"

	"github.com/yogasw/wick/internal/agents/providersync"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/jobs"
	connectorrunspurge "github.com/yogasw/wick/internal/jobs/connector-runs-purge"
	connectorrunsreaper "github.com/yogasw/wick/internal/jobs/connector-runs-reaper"
	jobplugin "github.com/yogasw/wick/internal/jobs/plugin"
	providerstorageretention "github.com/yogasw/wick/internal/jobs/provider-storage-retention"
	providerstoragesync "github.com/yogasw/wick/internal/jobs/provider-storage-sync"
	sessionconnectorsexpiry "github.com/yogasw/wick/internal/jobs/session-connectors-expiry"
	"github.com/yogasw/wick/internal/manager"
	"github.com/yogasw/wick/internal/pkg/config"
	"github.com/yogasw/wick/internal/pkg/postgres"
	pluginreplace "github.com/yogasw/wick/internal/plugins/replace"
	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/internal/tools"
	"github.com/yogasw/wick/pkg/job"
	wickplugin "github.com/yogasw/wick/pkg/plugin"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func NewServer() *Server {
	cfg := config.Load()
	if pqwrap.RemoteRequired() {
		if _, err := pqwrap.Load(); err != nil {
			log.Fatal().Err(err).Msg("workspace RKMS boot locked")
		}
	}
	db := postgres.NewGORM(cfg.Database)
	postgres.Migrate(db)

	// Built-in maintenance jobs whose RunFunc needs DB access are
	// registered here, after DB init, so the closure can capture the
	// same handle the worker uses. Must run BEFORE the configs loop
	// below so the job's typed Config rows get seeded too. Same call
	// runs in internal/pkg/api/server.go so the web process also sees
	// the row in /admin/jobs.
	connectorrunspurge.Register(db)
	connectorrunsreaper.Register(db)
	sessionconnectorsexpiry.Register()
	syncMgr := providersync.New(db)
	providerstoragesync.Register(syncMgr)
	providerstorageretention.Register(syncMgr)

	// Static built-in modules — same idempotent calls the web server
	// makes. The worker only needs the tool/job rows so configs.Bootstrap
	// below seeds the right per-key rows; the connector list is unused
	// here but cheap to register and keeps both processes' registries
	// identical.
	tools.RegisterBuiltins()
	jobs.RegisterBuiltins()

	// Job plugins (plugins/jobs/<key>) register like built-in jobs, before
	// validation and the configs bootstrap so their config rows get seeded.
	jobPluginStore := connplugin.NewStateStore(db)
	if n := jobplugin.Load(connplugin.KindDir(wickplugin.KindJob), jobPluginStore.Enabled, jobPluginStore.Record); n > 0 {
		log.Info().Int("plugins", n).Msg("job plugins: loaded")
	}
	// Jobs replaced by a plugin (job.Meta.Replaces) are dropped here too so
	// the worker never schedules them; the web server runs the data
	// migration itself (internal/plugins/replace).
	pluginreplace.Prepare(jobs.All(), nil, jobs.Unregister, nil)

	// Reconcile the configs table so job.Ctx.Cfg(...) sees the same
	// cached values the web process uses. Seeds per-tool / per-job
	// rows the same way internal/pkg/api/server.go does.
	configsSvc := configs.NewService(db)
	var extraConfigs []entity.Config
	for _, m := range tools.All() {
		for _, row := range m.Configs {
			row.Owner = m.Meta.Key
			extraConfigs = append(extraConfigs, row)
		}
	}
	for _, jm := range jobs.All() {
		for _, row := range jm.Configs {
			row.Owner = jm.Meta.Key
			extraConfigs = append(extraConfigs, row)
		}
	}
	if err := configsSvc.Bootstrap(context.Background(), extraConfigs...); err != nil {
		log.Fatal().Msgf("configs bootstrap: %s", err.Error())
	}

	connectors.RegisterProfile(configsSvc.Profile())
	// file_io.* admin settings, read per write so edits apply live.
	connectors.SetFileSettingLoader(configsSvc.Get)

	pluginStore := connplugin.NewStateStore(db)
	var pluginMgr *connplugin.Manager
	if mgr, n, err := connplugin.Load(connplugin.DefaultDir(), 5*time.Minute, pluginStore.Enabled); err != nil {
		log.Warn().Err(err).Msg("connector plugins: load failed")
	} else if mgr != nil {
		log.Info().Int("plugins", n).Msg("connector plugins: loaded")
		pluginMgr = mgr
	}

	jobsSvc := manager.NewServiceFromDB(db)
	jobsSvc.SetHidden(pluginreplace.IsReplaced)
	jobsSvc.SetConfigReader(configsSvc)

	return &Server{jobsSvc: jobsSvc, pluginMgr: pluginMgr}
}

type Server struct {
	jobsSvc   *manager.Service
	pluginMgr *connplugin.Manager
}

// Run bootstraps jobs and starts the scheduler loop. Cancel ctx to
// stop. Returns nil on clean shutdown or the bootstrap error.
func (s *Server) Run(ctx context.Context) error {
	defer func() {
		if s.pluginMgr != nil {
			s.pluginMgr.KillAll()
		}
	}()

	logger := zerolog.Ctx(ctx)
	allJobs := jobs.All()
	if err := job.ValidateJobs(allJobs); err != nil {
		return err
	}
	if err := s.jobsSvc.Bootstrap(ctx, allJobs); err != nil {
		return err
	}
	logger.Info().Msgf("worker: bootstrapped %d job(s)", len(allJobs))

	return RunScheduler(ctx, s.jobsSvc)
}

// RunScheduler ticks every 60s and dispatches RunCron for jobs whose
// cron expression matches the current minute. Blocks until ctx is
// cancelled. Caller must have already bootstrapped jobs on jobsSvc.
//
// Exposed so a single-node entrypoint (server + worker in one process)
// can share one *manager.Service with the HTTP layer instead of running
// two competing schedulers — see cmd/lab/all.go.
func RunScheduler(ctx context.Context, jobsSvc *manager.Service) error {
	logger := zerolog.Ctx(ctx)

	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	logger.Info().Msg("worker: scheduler started (checking every 60s)")

	tick(ctx, jobsSvc)

	for {
		select {
		case <-ticker.C:
			tick(ctx, jobsSvc)
		case <-ctx.Done():
			logger.Info().Msg("worker: shutting down")
			return nil
		}
	}
}

func tick(ctx context.Context, jobsSvc *manager.Service) {
	logger := zerolog.Ctx(ctx)
	enabled, err := jobsSvc.ListEnabledJobs(ctx)
	if err != nil {
		logger.Error().Err(err).Msg("worker: list enabled jobs")
		return
	}

	now := time.Now()
	for i := range enabled {
		j := &enabled[i]
		// Sweep stuck rows for this job before evaluating cron. A
		// job stuck in last_status="running" blocks every subsequent
		// cron tick (RunCron refuses to start an already-running
		// job), so this is what lets the cap of max_timeout_min
		// actually mean something — without it, recovery required a
		// server restart. Skip jobs that already report idle to save
		// a redundant query in the common case.
		if j.LastStatus == entity.JobStatusRunning {
			if reset, err := jobsSvc.ResetStuckForJob(ctx, j); err != nil {
				logger.Warn().Err(err).Str("job", j.Key).Msg("worker: reset stuck failed")
			} else if reset {
				logger.Warn().Str("job", j.Key).Msg("worker: reset stuck job (timed out past max_timeout_min)")
			}
		}

		if j.Schedule == "" {
			continue
		}
		if !cronMatchesNow(j.Schedule, now) {
			continue
		}
		runID, err := jobsSvc.RunCron(ctx, j.Key)
		if err != nil {
			logger.Warn().Str("job", j.Key).Err(err).Msg("worker: skip run")
			continue
		}
		logger.Info().Str("job", j.Key).Str("run_id", runID).Msg("worker: triggered")
	}
}

// ── Cron expression matching ─────────────────────────────────────

func cronMatchesNow(expr string, now time.Time) bool {
	fields := splitFields(expr)
	if len(fields) != 5 {
		return false
	}
	values := [5]int{now.Minute(), now.Hour(), now.Day(), int(now.Month()), int(now.Weekday())}
	ranges := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}}
	for i, field := range fields {
		if !fieldMatches(field, values[i], ranges[i][0], ranges[i][1]) {
			return false
		}
	}
	return true
}

func splitFields(s string) []string {
	var fields []string
	start := -1
	for i, c := range s {
		if c == ' ' || c == '\t' {
			if start >= 0 {
				fields = append(fields, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		fields = append(fields, s[start:])
	}
	return fields
}

func fieldMatches(field string, value, min, max int) bool {
	for _, part := range splitComma(field) {
		if partMatches(part, value, min, max) {
			return true
		}
	}
	return false
}

func partMatches(part string, value, min, max int) bool {
	if part == "*" {
		return true
	}
	if len(part) > 2 && part[0] == '*' && part[1] == '/' {
		step := atoi(part[2:])
		if step <= 0 {
			return false
		}
		return (value-min)%step == 0
	}
	if dashIdx := indexOf(part, '-'); dashIdx > 0 {
		slashIdx := indexOf(part, '/')
		var rangeStart, rangeEnd, step int
		if slashIdx > 0 {
			rangeStart = atoi(part[:dashIdx])
			rangeEnd = atoi(part[dashIdx+1 : slashIdx])
			step = atoi(part[slashIdx+1:])
		} else {
			rangeStart = atoi(part[:dashIdx])
			rangeEnd = atoi(part[dashIdx+1:])
			step = 1
		}
		if step <= 0 {
			step = 1
		}
		if value < rangeStart || value > rangeEnd {
			return false
		}
		return (value-rangeStart)%step == 0
	}
	return atoi(part) == value
}

func splitComma(s string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func indexOf(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}
