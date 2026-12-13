package agents

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/internal/agents/provider/logintty"
)

// usage_recorder.go keeps a history of provider accounts' rate-limit
// windows. Off by default (usage_limit_record); when on it covers every
// provider with a usage API, new ones included (usage_limit_record_all,
// default), or only those ticked "Record usage limit history" on the
// Providers page. One reading = one JSON file (provider.WriteUsageRecord).
//
// It is a HOOK, not a poller: every good reading the usage cache receives
// — a usage check answered (the Usage panel, failover, Re-check) or the
// CLI reporting its limits during a turn — is handed to
// recordUsageReading and saved when it says something new (a window's
// whole percent or reset moved) or the last file is older than the
// provider's fallback interval. Only when nothing arrived for that long
// does the fallback loop ask the paced cache for a reading, whose answer
// then lands through the same hook.

const (
	usageRecorderTick         = time.Minute
	usageRecorderProbeTimeout = time.Minute
	usageRecorderPruneEvery   = 24 * time.Hour
)

// usageRecordWindows converts the cache's windows to the file form,
// skipping per-account placeholders that only carry an error.
func usageRecordWindows(ws []logintty.UsageWindow) []provider.UsageRecordWindow {
	out := make([]provider.UsageRecordWindow, 0, len(ws))
	for _, w := range ws {
		if w.Key == "" || w.Error != "" {
			continue
		}
		key := w.Key
		if w.Account != "" {
			key = w.Account + ":" + w.Key
		}
		out = append(out, provider.UsageRecordWindow{Key: key, Utilization: w.Utilization, ResetsAt: w.ResetsAt, ObservedAt: w.ObservedAt})
	}
	return out
}

// usageRecordChanged reports whether cur says something last did not: a
// window appeared, its whole percent moved, or its reset time moved.
func usageRecordChanged(last, cur []provider.UsageRecordWindow) bool {
	old := make(map[string]provider.UsageRecordWindow, len(last))
	for _, w := range last {
		old[w.Key] = w
	}
	for _, w := range cur {
		o, ok := old[w.Key]
		if !ok || math.Floor(o.Utilization) != math.Floor(w.Utilization) {
			return true
		}
		d := w.ResetsAt.Sub(o.ResetsAt)
		if d > time.Minute || d < -time.Minute {
			return true
		}
	}
	return false
}

// usageRecordReset reports whether a window reset between prev and cur:
// its reset time moved forward, or its utilization fell sharply.
func usageRecordReset(prev, cur []provider.UsageRecordWindow) bool {
	old := map[string]provider.UsageRecordWindow{}
	for _, w := range prev {
		old[w.Key] = w
	}
	for _, w := range cur {
		o, ok := old[w.Key]
		if !ok {
			continue
		}
		if !o.ResetsAt.IsZero() && w.ResetsAt.After(o.ResetsAt.Add(time.Minute)) {
			return true
		}
		if o.Utilization-w.Utilization >= 20 {
			return true
		}
	}
	return false
}

type usageRecorder struct {
	mu  sync.Mutex // one writer, so two hooks never race on "last"
	now func() time.Time
	// settings is the global switch and the all-providers choice.
	settings  func() (enabled, all bool)
	instances func() ([]provider.Instance, error)
	// identity is the usage cache key of ins (the account it logs in as).
	identity func(ins provider.Instance) string
	// probe asks the paced cache for a reading of ins and waits for it;
	// a good answer arrives through onReading, a failure is returned.
	probe     func(ctx context.Context, ins provider.Instance) string
	write     func(provider.UsageRecord) error
	last      func(key string) (provider.UsageRecord, bool)
	prune     func(key string, before time.Time) int
	lastPrune time.Time
}

func newUsageRecorder() *usageRecorder {
	return &usageRecorder{
		now:       time.Now,
		settings:  usageLimitRecordSettings,
		instances: provider.Load,
		identity: func(ins provider.Instance) string {
			k, _, _ := usageFetchFor(ins)
			return k
		},
		probe: probeUsageForRecord,
		write: provider.WriteUsageRecord,
		last:  provider.LastUsageRecord,
		prune: provider.PruneUsageRecords,
	}
}

// recording lists the instances the recorder covers right now.
func (r *usageRecorder) recording() []provider.Instance {
	enabled, everyProvider := r.settings()
	if !enabled {
		return nil
	}
	all, err := r.instances()
	if err != nil {
		return nil
	}
	var out []provider.Instance
	for _, ins := range all {
		// A sharer's login is its owner's: recording it too would only
		// duplicate the owner's files.
		if ins.Disabled || ins.AuthFrom != "" || !logintty.SupportsUsage(ins.Type) {
			continue
		}
		if everyProvider || provider.UsageRecordPolicyOf(ins).Enabled {
			out = append(out, ins)
		}
	}
	return out
}

// onReading is the hook: one good reading of the account behind
// identity, from source ("probe" or "observed"), taken at.
func (r *usageRecorder) onReading(identity, source string, ws []logintty.UsageWindow, at time.Time) {
	if enabled, _ := r.settings(); !enabled {
		return
	}
	cur := usageRecordWindows(ws)
	if len(cur) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ins := range r.recording() {
		if r.identity(ins) != identity {
			continue
		}
		key := string(ins.Type) + "/" + ins.Name
		last, have := r.last(key)
		now := r.now()
		if have && last.Error == "" && !usageRecordChanged(last.Windows, cur) &&
			now.Sub(last.TakenAt) < provider.UsageRecordPolicyOf(ins).Every {
			continue
		}
		rec := provider.UsageRecord{Provider: key, TakenAt: now, FetchedAt: at, Windows: cur, Source: source}
		if have {
			rec.Reset = usageRecordReset(last.Windows, cur)
		}
		if err := r.write(rec); err != nil {
			log.Warn().Err(err).Str("provider", key).Msg("usage recorder: write failed")
		}
	}
}

// tick is the fallback: an instance with no file within its interval is
// asked for a reading. A good answer is saved by the hook; a failed one
// is saved as an error file, which also restarts the interval.
func (r *usageRecorder) tick(ctx context.Context) {
	ins := r.recording()
	now := r.now()
	doPrune := now.Sub(r.lastPrune) >= usageRecorderPruneEvery
	if doPrune && len(ins) > 0 {
		r.lastPrune = now
	}
	for _, in := range ins {
		if ctx.Err() != nil {
			return
		}
		key := string(in.Type) + "/" + in.Name
		if doPrune {
			r.prune(key, now.Add(-provider.UsageRecordRetention))
		}
		every := provider.UsageRecordPolicyOf(in).Every
		if last, have := r.last(key); have && now.Sub(last.TakenAt) < every {
			continue
		}
		failure := r.probe(ctx, in)
		r.mu.Lock()
		last, have := r.last(key)
		if failure != "" && (!have || r.now().Sub(last.TakenAt) >= every) {
			if err := r.write(provider.UsageRecord{Provider: key, TakenAt: r.now(), Source: "fallback", Error: failure}); err != nil {
				log.Warn().Err(err).Str("provider", key).Msg("usage recorder: write failed")
			}
		}
		r.mu.Unlock()
	}
}

// probeUsageForRecord asks the paced cache for a fresh reading of ins and
// waits for it. "" = a good reading is there (the hook saved it if it was
// new); otherwise the failure to record.
func probeUsageForRecord(ctx context.Context, ins provider.Instance) string {
	k, fetch, resets := usageFetchFor(ins)
	if ch := usageProbes.autoRefresh(k, fetch, resets); ch != nil {
		wctx, cancel := context.WithTimeout(ctx, usageRecorderProbeTimeout)
		select {
		case <-ch:
		case <-wctx.Done():
		}
		cancel()
	}
	q, ok := ProviderAccountQuota(ctx, string(ins.Type)+"/"+ins.Name)
	switch {
	case !ok:
		return "provider not found"
	case q.Err != "":
		return q.Err
	case q.Pending:
		return "no reading yet"
	case q.LastErr != "":
		return "usage check failed: " + q.LastErr
	}
	return ""
}

// usageLimitRecordSettings reads usage_limit_record (absent = off) and
// usage_limit_record_all (absent = on).
func usageLimitRecordSettings() (enabled, all bool) {
	if globalConfigs == nil {
		return false, true
	}
	enabled = globalConfigs.GetOwned("agents", "usage_limit_record") == "true"
	all = globalConfigs.GetOwned("agents", "usage_limit_record_all") != "false"
	return enabled, all
}

var (
	usageRecorderOnce sync.Once
	theUsageRecorder  *usageRecorder

	usageRecorderMu   sync.Mutex
	usageRecorderStop context.CancelFunc
	usageRecorderDone chan struct{}
)

func sharedUsageRecorder() *usageRecorder {
	usageRecorderOnce.Do(func() { theUsageRecorder = newUsageRecorder() })
	return theUsageRecorder
}

// The hook is installed here, not in newUsageCache: the recorder reads
// through the cache, so wiring it at construction is an init cycle.
func init() { usageProbes.onGood = recordUsageReading }

// recordUsageReading is the usage cache's onGood hook. Cheap when the
// feature is off: one config read.
func recordUsageReading(identity, source string, ws []logintty.UsageWindow, at time.Time) {
	if enabled, _ := usageLimitRecordSettings(); !enabled {
		return
	}
	go sharedUsageRecorder().onReading(identity, source, ws, at)
}

// startUsageRecorder starts the fallback loop. Idempotent.
func startUsageRecorder() {
	usageRecorderMu.Lock()
	defer usageRecorderMu.Unlock()
	if usageRecorderStop != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	usageRecorderStop, usageRecorderDone = cancel, done
	r := sharedUsageRecorder()
	go func() {
		defer close(done)
		t := time.NewTicker(usageRecorderTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.tick(ctx)
			}
		}
	}()
}

// StopUsageRecorder stops the fallback loop at shutdown and waits for it.
func StopUsageRecorder() {
	usageRecorderMu.Lock()
	stop, done := usageRecorderStop, usageRecorderDone
	usageRecorderStop, usageRecorderDone = nil, nil
	usageRecorderMu.Unlock()
	if stop == nil {
		return
	}
	stop()
	<-done
}
