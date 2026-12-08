package agents

import (
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
)

// usage_history_dto.go adds the recorded usage limit history (see
// usage_recorder.go) to the usage panels' existing responses — the
// provider page's Usage panel and the composer's /usage popover — so they
// show the last days without a request of their own. It reads the
// in-memory recent readings (provider.RecentUsageRecords), never a probe.

// usageHistoryDays is how many day buckets a panel shows.
const usageHistoryDays = 7

type usageHistoryWindowDTO struct {
	Key    string  `json:"key"`
	Used   float64 `json:"used"`
	Last   float64 `json:"last"`
	Max    float64 `json:"max"`
	Resets int     `json:"resets,omitempty"`
}

type usageHistoryDayDTO struct {
	Start    string                  `json:"start"`
	Readings int                     `json:"readings"`
	Windows  []usageHistoryWindowDTO `json:"windows"`
}

// usageHistoryDTO is what a panel draws: day buckets that start at the
// weekly window's reset hour, so one bar is one day of that window.
type usageHistoryDTO struct {
	DayStartHour int                  `json:"day_start_hour"`
	Days         []usageHistoryDayDTO `json:"days"`
}

// usageHistoryOf builds ins's history for a panel, nil when nothing was
// recorded (recording off, or not yet). A sharer shows its owner's.
func usageHistoryOf(ins provider.Instance, now time.Time) *usageHistoryDTO {
	owner, _ := provider.AuthOwner(ins)
	key := string(owner.Type) + "/" + owner.Name
	loc := time.Local
	startHour := 0
	recs := provider.RecentUsageRecords(key, now.Add(-(usageHistoryDays+1)*24*time.Hour))
	if len(recs) == 0 {
		return nil
	}
	// Day boundary = the hour the weekly window resets, from the newest
	// reading that knows it.
	for i := len(recs) - 1; i >= 0; i-- {
		found := false
		for _, w := range recs[i].Windows {
			if w.Key == "seven_day" && !w.ResetsAt.IsZero() {
				startHour, found = w.ResetsAt.In(loc).Hour(), true
				break
			}
		}
		if found {
			break
		}
	}
	buckets := provider.UsageRecordBuckets(recs, "day", startHour, loc)
	if len(buckets) > usageHistoryDays {
		buckets = buckets[len(buckets)-usageHistoryDays:]
	}
	out := &usageHistoryDTO{DayStartHour: startHour}
	for _, b := range buckets {
		d := usageHistoryDayDTO{Start: b.Start.UTC().Format(time.RFC3339), Readings: b.Readings}
		for _, w := range b.Windows {
			d.Windows = append(d.Windows, usageHistoryWindowDTO{Key: w.Key, Used: w.Used, Last: w.Last, Max: w.Max, Resets: w.Resets})
		}
		out.Days = append(out.Days, d)
	}
	return out
}
