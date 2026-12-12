package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// usagerecord.go is the per-instance "record usage limit history" switch
// and the files it writes: one JSON file per reading of the account's
// rate-limit windows, under <app>/providers/usages/<type>-<name>/. What
// triggers a write (every good reading the usage cache receives, plus an
// hourly fallback) lives in tools/agents (usage_recorder.go); this file
// owns the settings and the storage, so readers (the Wick Manager op,
// tests) need nothing from that package.

// UsageSupported reports whether type t has a usage API wick can read
// (logintty.SupportsUsage answers from here, so the list lives once).
func UsageSupported(t Type) bool {
	switch t {
	case TypeClaude, TypeCodex, TypeOMP, TypeOpencode, TypeAgy:
		return true
	}
	return false
}

func usageSupported(t Type) bool { return UsageSupported(t) }

// UsageRecordConfig is the per-instance section on the provider page.
type UsageRecordConfig struct {
	UsageRecord        bool `wick:"bool;key=usage_record;desc=Record usage limit history for this provider: every good reading of its rate-limit windows (Session 5hr, Weekly…) wick receives, from a usage check or from the CLI's own rate-limit reports, is kept as a JSON file under providers/usages/<type>-<name>/. Applies when Usage Limit History is on in Agents settings and not set to all providers (then every provider records)."`
	UsageRecordMinutes int  `wick:"number;key=usage_record_minutes;desc=Fallback: when no reading arrived for this many minutes, wick asks for one through the paced usage check (and records an unchanged reading again after this long). Empty or 0 = 60."`
}

// DefaultUsageRecordMinutes is the fallback interval.
const DefaultUsageRecordMinutes = 60

// UsageRecordRetention is how long reading files are kept.
const UsageRecordRetention = 90 * 24 * time.Hour

// UsageRecordPolicy is an instance's recording settings, defaults filled in.
type UsageRecordPolicy struct {
	Enabled bool // ticked on the provider page
	Every   time.Duration
}

// UsageRecordPolicyOf resolves ins's recording settings.
func UsageRecordPolicyOf(ins Instance) UsageRecordPolicy {
	n := ins.UsageRecordMinutes
	if n <= 0 {
		n = DefaultUsageRecordMinutes
	}
	return UsageRecordPolicy{Enabled: ins.UsageRecord, Every: time.Duration(n) * time.Minute}
}

// IsUsageRecordKey reports whether key is one of the recording settings.
func IsUsageRecordKey(key string) bool {
	return key == "usage_record" || key == "usage_record_minutes"
}

func validateUsageRecordKey(key, value string) error {
	if key == "usage_record" {
		return nil
	}
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fmt.Errorf("%s must be a whole number, got %q", key, v)
	}
	if n > 7*24*60 {
		return fmt.Errorf("%s is too large: %d", key, n)
	}
	return nil
}

func applyUsageRecordKey(ins *Instance, key, value string) {
	switch key {
	case "usage_record":
		ins.UsageRecord = value == "true" || value == "on"
	case "usage_record_minutes":
		ins.UsageRecordMinutes, _ = strconv.Atoi(strings.TrimSpace(value))
	}
}

// UsageRecordWindow is one rate-limit window in a reading.
type UsageRecordWindow struct {
	Key         string    `json:"key"`
	Utilization float64   `json:"utilization"` // percent, 0-100
	ResetsAt    time.Time `json:"resets_at,omitempty"`
	ObservedAt  time.Time `json:"observed_at,omitempty"`
}

// UsageRecord is one reading, one file.
type UsageRecord struct {
	Provider string `json:"provider"` // type/name
	// TakenAt is when the recorder wrote it; FetchedAt is when the figure
	// itself was read from the vendor (a paced probe may serve a reading
	// a little older than TakenAt).
	TakenAt   time.Time           `json:"taken_at"`
	FetchedAt time.Time           `json:"fetched_at,omitempty"`
	Windows   []UsageRecordWindow `json:"windows,omitempty"`
	// Source is where the reading came from: probe (a usage check
	// answered), observed (the CLI reported its limits during a turn) or
	// fallback (no reading arrived within the fallback interval; the
	// check failed, see Error).
	Source string `json:"source"`
	// Reset is set when a window reset since the previous reading.
	Reset bool   `json:"reset,omitempty"`
	Error string `json:"error,omitempty"`
}

// usageRecordRoot is where reading folders live; "" = off (tests unless
// they point it somewhere).
var usageRecordRoot = func() string {
	if testing.Testing() {
		return ""
	}
	dir, err := modelStateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(dir), "usages")
}

// SetUsageRecordRootForTest points the reading folders at dir.
func SetUsageRecordRootForTest(dir string) func() {
	prev := usageRecordRoot
	usageRecordRoot = func() string { return dir }
	usageRecentMu.Lock()
	usageRecent = map[string][]UsageRecord{}
	usageRecentMu.Unlock()
	return func() { usageRecordRoot = prev }
}

var usageRecordMu sync.Mutex

const usageRecordTimeLayout = "2006-01-02T15-04-05Z"

// usageRecordDir is the folder of one instance's readings.
func usageRecordDir(providerKey string) (string, error) {
	root := usageRecordRoot()
	if root == "" {
		return "", fmt.Errorf("usage records are off in this run mode")
	}
	t, name, ok := strings.Cut(providerKey, "/")
	if !ok || t == "" || name == "" || strings.ContainsAny(providerKey, `\.`) || strings.Count(providerKey, "/") != 1 {
		return "", fmt.Errorf("invalid provider key %q (want type/name)", providerKey)
	}
	return filepath.Join(root, t+"-"+name), nil
}

// WriteUsageRecord stores r as <dir>/<taken_at UTC>.json.
func WriteUsageRecord(r UsageRecord) error {
	dir, err := usageRecordDir(r.Provider)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	usageRecordMu.Lock()
	defer usageRecordMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, r.TakenAt.UTC().Format(usageRecordTimeLayout)+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	rememberUsageRecord(r)
	return nil
}

// usageRecordFileTime parses a reading's file name.
func usageRecordFileTime(name string) (time.Time, bool) {
	base, ok := strings.CutSuffix(name, ".json")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(usageRecordTimeLayout, base)
	return t, err == nil
}

// ReadUsageRecords returns the instance's readings taken in [since,
// until) (zero = open end), oldest first, at most limit (0 = all; the
// newest are kept when cut).
func ReadUsageRecords(providerKey string, since, until time.Time, limit int) ([]UsageRecord, error) {
	dir, err := usageRecordDir(providerKey)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		t, ok := usageRecordFileTime(e.Name())
		if !ok || (!since.IsZero() && t.Before(since)) || (!until.IsZero() && !t.Before(until)) {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names) // the layout sorts by time
	if limit > 0 && len(names) > limit {
		names = names[len(names)-limit:]
	}
	out := make([]UsageRecord, 0, len(names))
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		var r UsageRecord
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// LastUsageRecord is the instance's newest reading, ok false when none.
func LastUsageRecord(providerKey string) (UsageRecord, bool) {
	rs, err := ReadUsageRecords(providerKey, time.Time{}, time.Time{}, 1)
	if err != nil || len(rs) == 0 {
		return UsageRecord{}, false
	}
	return rs[0], true
}

// PruneUsageRecords drops the instance's readings older than before.
func PruneUsageRecords(providerKey string, before time.Time) int {
	dir, err := usageRecordDir(providerKey)
	if err != nil {
		return 0
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if t, ok := usageRecordFileTime(e.Name()); ok && t.Before(before) {
			if os.Remove(filepath.Join(dir, e.Name())) == nil {
				n++
			}
		}
	}
	return n
}

// The recent readings of every instance are kept in memory, so a panel
// that shows the last days of history reads no files: an instance's
// folder is read once (the first time it is asked for), then every
// WriteUsageRecord appends to it. Only usageRecentKeep is held.
const usageRecentKeep = 8 * 24 * time.Hour

var (
	usageRecentMu sync.Mutex
	usageRecent   = map[string][]UsageRecord{}
)

// rememberUsageRecord appends r to the in-memory recent readings of its
// instance, when that instance was already loaded.
func rememberUsageRecord(r UsageRecord) {
	usageRecentMu.Lock()
	defer usageRecentMu.Unlock()
	rs, ok := usageRecent[r.Provider]
	if !ok {
		return // loaded from disk on first read, which includes r
	}
	rs = append(rs, r)
	cut := r.TakenAt.Add(-usageRecentKeep)
	i := 0
	for i < len(rs) && rs[i].TakenAt.Before(cut) {
		i++
	}
	usageRecent[r.Provider] = append([]UsageRecord(nil), rs[i:]...)
}

// RecentUsageRecords returns the instance's readings since since (at most
// usageRecentKeep back), oldest first, from memory.
func RecentUsageRecords(providerKey string, since time.Time) []UsageRecord {
	usageRecentMu.Lock()
	rs, ok := usageRecent[providerKey]
	usageRecentMu.Unlock()
	if !ok {
		loaded, err := ReadUsageRecords(providerKey, time.Now().Add(-usageRecentKeep), time.Time{}, 0)
		if err != nil {
			return nil
		}
		usageRecentMu.Lock()
		if cur, again := usageRecent[providerKey]; again {
			loaded = cur
		} else {
			usageRecent[providerKey] = loaded
		}
		usageRecentMu.Unlock()
		rs = loaded
	}
	out := make([]UsageRecord, 0, len(rs))
	for _, r := range rs {
		if !r.TakenAt.Before(since) {
			out = append(out, r)
		}
	}
	return out
}
