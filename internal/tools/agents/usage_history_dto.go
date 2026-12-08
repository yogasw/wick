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

// usageSeriesMaxPoints caps one window's series so a busy week does not
// bloat the panel response; older points are thinned, the newest kept.
const usageSeriesMaxPoints = 2000

type usageSeriesPointDTO struct {
	T   int64   `json:"t"` // epoch ms
	Pct float64 `json:"pct"`
}

// usageSeriesDTO is every recorded reading of one window: the panel's
// chart (minute / hour / day buckets) and its run-out projection.
type usageSeriesDTO struct {
	Key      string                `json:"key"`
	ResetsAt string                `json:"resets_at,omitempty"`
	Points   []usageSeriesPointDTO `json:"points"`
}

// usageSeriesOf returns ins's readings per window over the history span,
// nil when nothing was recorded. Same source as usageHistoryOf.
func usageSeriesOf(ins provider.Instance, now time.Time) []usageSeriesDTO {
	owner, _ := provider.AuthOwner(ins)
	key := string(owner.Type) + "/" + owner.Name
	recs := provider.RecentUsageRecords(key, now.Add(-usageHistoryDays*24*time.Hour))
	if len(recs) == 0 {
		return nil
	}
	idx := map[string]int{}
	var out []usageSeriesDTO
	for _, r := range recs {
		for _, w := range r.Windows {
			i, ok := idx[w.Key]
			if !ok {
				i = len(out)
				idx[w.Key] = i
				out = append(out, usageSeriesDTO{Key: w.Key})
			}
			out[i].Points = append(out[i].Points, usageSeriesPointDTO{T: r.TakenAt.UnixMilli(), Pct: w.Utilization})
			if !w.ResetsAt.IsZero() {
				out[i].ResetsAt = w.ResetsAt.UTC().Format(time.RFC3339)
			}
		}
	}
	for i := range out {
		out[i].Points = thinUsagePoints(out[i].Points, usageSeriesMaxPoints)
	}
	return out
}

// thinUsagePoints keeps at most max points, evenly spread, always keeping
// the last one (the current value).
func thinUsagePoints(p []usageSeriesPointDTO, max int) []usageSeriesPointDTO {
	if len(p) <= max || max < 2 {
		return p
	}
	out := make([]usageSeriesPointDTO, 0, max)
	step := float64(len(p)-1) / float64(max-1)
	for i := 0; i < max-1; i++ {
		out = append(out, p[int(float64(i)*step)])
	}
	return append(out, p[len(p)-1])
}
