package provider

import "time"

// UsageWindowUse is one window's movement inside a bucket.
type UsageWindowUse struct {
	Key   string  `json:"key"`
	First float64 `json:"first"`
	Last  float64 `json:"last"`
	// Used is the percent spent in the bucket: the sum of every rise
	// between consecutive readings, so a reset inside the bucket does not
	// turn the day negative.
	Used     float64   `json:"used"`
	Max      float64   `json:"max"`
	ResetsAt time.Time `json:"resets_at,omitempty"`
	Resets   int       `json:"resets,omitempty"`
}

type UsageBucket struct {
	Start    time.Time        `json:"start"`
	Readings int              `json:"readings"`
	Errors   int              `json:"errors,omitempty"`
	Windows  []UsageWindowUse `json:"windows"`
}

// UsageBuckets folds readings (oldest first) into day or hour
// buckets. The first rise of a bucket is measured from the previous
// bucket's last reading, so buckets add up to the whole range.
func UsageRecordBuckets(recs []UsageRecord, group string, dayStartHour int, loc *time.Location) []UsageBucket {
	if dayStartHour < 0 || dayStartHour > 23 {
		dayStartHour = 0
	}
	bucketOf := func(t time.Time) time.Time {
		t = t.In(loc)
		if group == "hour" {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
		}
		d := time.Date(t.Year(), t.Month(), t.Day(), dayStartHour, 0, 0, 0, loc)
		if t.Before(d) {
			d = d.AddDate(0, 0, -1)
		}
		return d
	}
	var out []UsageBucket
	prev := map[string]UsageRecordWindow{}
	for _, r := range recs {
		b := bucketOf(r.TakenAt)
		if len(out) == 0 || !out[len(out)-1].Start.Equal(b) {
			out = append(out, UsageBucket{Start: b})
		}
		cur := &out[len(out)-1]
		cur.Readings++
		if r.Error != "" && len(r.Windows) == 0 {
			cur.Errors++
			continue
		}
		for _, w := range r.Windows {
			i := -1
			for j := range cur.Windows {
				if cur.Windows[j].Key == w.Key {
					i = j
				}
			}
			if i < 0 {
				first := w.Utilization
				if p, ok := prev[w.Key]; ok && !usageWindowReset(p, w) {
					first = p.Utilization
				}
				cur.Windows = append(cur.Windows, UsageWindowUse{Key: w.Key, First: first, Last: first, Max: first})
				i = len(cur.Windows) - 1
			}
			u := &cur.Windows[i]
			if p, ok := prev[w.Key]; ok && usageWindowReset(p, w) {
				u.Resets++
				u.Used += w.Utilization // spent since the reset
			} else if w.Utilization > u.Last {
				u.Used += w.Utilization - u.Last
			}
			u.Last = w.Utilization
			if w.Utilization > u.Max {
				u.Max = w.Utilization
			}
			u.ResetsAt = w.ResetsAt
			prev[w.Key] = w
		}
	}
	for i := range out {
		for j := range out[i].Windows {
			w := &out[i].Windows[j]
			w.Used = float64(int(w.Used*10+0.5)) / 10
		}
	}
	return out
}

// usageWindowReset reports whether the window reset between two
// readings: its reset time moved on, or its utilization fell.
func usageWindowReset(prev, cur UsageRecordWindow) bool {
	if !prev.ResetsAt.IsZero() && cur.ResetsAt.After(prev.ResetsAt.Add(time.Minute)) {
		return true
	}
	return cur.Utilization+1 < prev.Utilization
}
