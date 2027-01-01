package logintty

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// agyUsageJSON is the part of `agy usage --json` wick reads: per model
// group, the remaining share of each limit window.
type agyUsageJSON struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  struct {
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string  `json:"id"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// agyUsageRunner execs `agy usage --json`. Swapped in tests.
var agyUsageRunner = func(ctx context.Context, env []string) ([]byte, error) {
	cmd, release, err := cliCommand(ctx, agyHomeEnv(env), "agy", "usage", "--json")
	if err != nil {
		return nil, err
	}
	defer release()
	return cmd.Output()
}

var (
	agyUsageMu    sync.Mutex
	agyUsageCache = map[string]agyUsageEntry{}
)

type agyUsageEntry struct {
	at  time.Time
	ws  []UsageWindow
	err error
}

// agyUsageTTL bounds how often the CLI is run for one login: the usage
// probe and the provider card both ask, and each run is a network call.
const agyUsageTTL = 2 * time.Minute

// agyUsageErrTTL is how long a FAILED probe is remembered. It is short on
// purpose: right after a login agy may not answer yet, and a 2-minute
// cached failure kept the usage card empty until the next chat.
const agyUsageErrTTL = 10 * time.Second

// readAgyUsage maps agy's weekly (and any other) buckets to usage
// windows. agy reports what is LEFT; wick shows what is used.
func readAgyUsage(env []string) ([]UsageWindow, error) {
	key := agyConfigDir(env) + "|" + envValue(env, "WICK_ACCOUNT_BIN")
	agyUsageMu.Lock()
	if e, ok := agyUsageCache[key]; ok && time.Since(e.at) < agyUsageTTLFor(e) {
		agyUsageMu.Unlock()
		return e.ws, e.err
	}
	agyUsageMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	out, err := agyUsageRunner(ctx, env)
	var ws []UsageWindow
	if err == nil {
		ws, err = parseAgyUsage(out, time.Now())
	}
	agyUsageMu.Lock()
	agyUsageCache[key] = agyUsageEntry{at: time.Now(), ws: ws, err: err}
	agyUsageMu.Unlock()
	return ws, err
}

func parseAgyUsage(out []byte, now time.Time) ([]UsageWindow, error) {
	var u agyUsageJSON
	if err := json.Unmarshal(out, &u); err != nil {
		return nil, fmt.Errorf("agy usage: unreadable output: %w", err)
	}
	if u.Status != "" && u.Status != "SUCCESS" {
		return nil, fmt.Errorf("agy usage: %s %s", u.Status, strings.TrimSpace(u.Response))
	}
	var ws []UsageWindow
	seen := map[string]bool{}
	for _, g := range u.Command.Data.Groups {
		for _, b := range g.Buckets {
			key := agyWindowKey(b.Window, b.ID)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			w := UsageWindow{Key: key, Utilization: (1 - b.RemainingFraction) * 100, ObservedAt: now}
			if w.Utilization < 0 {
				w.Utilization = 0
			}
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
				w.ResetsAt = t
			}
			ws = append(ws, w)
		}
	}
	if len(ws) == 0 {
		return nil, fmt.Errorf("agy usage: no limit reported")
	}
	return ws, nil
}

// agyWindowKey uses the same keys as the other providers so the rings
// and the usage report line up ("seven_day", "five_hour").
func agyWindowKey(window, id string) string {
	switch strings.ToLower(window) {
	case "weekly", "week", "7d":
		return "seven_day"
	case "five_hour", "5h":
		return "five_hour"
	case "daily", "day", "1d":
		return "one_day"
	}
	if window != "" {
		return window
	}
	return id
}

func agyUsageTTLFor(e agyUsageEntry) time.Duration {
	if e.err != nil {
		return agyUsageErrTTL
	}
	return agyUsageTTL
}
