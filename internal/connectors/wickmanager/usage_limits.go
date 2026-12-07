package wickmanager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/provider"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// usage_limits.go serves the usage limit history the recorder writes
// (provider.UsageRecord files): which instances record, their readings,
// and how much of each window was used per hour or per day. Plain file
// reads, so a workflow, watch or script gets it without an LLM turn.

type usageLimitProvidersInput struct{}

type usageLimitHistoryInput struct {
	Provider     string `wick:"required;desc=Provider key type/name, e.g. claude/work."`
	Since        string `wick:"desc=Start: YYYY-MM-DD, YYYY-MM-DDTHH:MM (server timezone) or RFC3339. Empty = 7 days ago."`
	Until        string `wick:"desc=End, same forms. Empty = now."`
	GroupBy      string `wick:"dropdown=day|hour|none;desc=day (default) or hour: per bucket the first and last utilization of each window and what was used in it (resets accounted for). none = only the raw readings."`
	DayStartHour int    `wick:"number;desc=Hour (server timezone, 0-23) a day bucket starts at, e.g. the hour the weekly window resets. Default 0."`
	Readings     bool   `wick:"bool;desc=Also return every raw reading. Default false (buckets only) unless group_by=none."`
}

func usageLimitOps(h *handlers) []connector.Operation {
	return []connector.Operation{
		connector.Op("usage_limit_providers", "Usage Limit Recording: Providers",
			"Whether usage limit history is recorded (off, all providers, or only the ticked ones — Agents settings › Usage Limit History) and, per provider instance, whether it is recorded, ticked, with the fallback interval and latest reading (utilization and reset time per window). Instances that cannot report limits are left out. Access: ADMIN ONLY. UI: <app_url>/agents/providers.",
			usageLimitProvidersInput{}, h.usageLimitProviders, wickdocs.Docs{}),
		connector.Op("usage_limit_history", "Usage Limit History",
			"The recorded rate-limit readings of one provider instance (Session 5hr, Weekly…) over a range, grouped per day or hour: first and last utilization of each window in the bucket and the percent used, adding up across a reset. Use it to see how fast a weekly limit is being spent. Needs recording switched on for that provider. Access: ADMIN ONLY.",
			usageLimitHistoryInput{}, h.usageLimitHistory, wickdocs.Docs{}),
	}
}

func (h *handlers) usageLimitProviders(c *connector.Ctx) (out any, err error) {
	start := time.Now()
	user, err := requireAdmin(c.Context())
	defer func() { logOp(user, "usage_limit_providers", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	all, err := provider.Load()
	if err != nil {
		return nil, err
	}
	enabled, everyProvider := false, true
	if h.deps.Configs != nil {
		enabled = h.deps.Configs.GetOwned("agents", "usage_limit_record") == "true"
		everyProvider = h.deps.Configs.GetOwned("agents", "usage_limit_record_all") != "false"
	}
	type row struct {
		Provider    string                `json:"provider"`
		Recording   bool                  `json:"recording"`
		Ticked      bool                  `json:"ticked"`
		Disabled    bool                  `json:"disabled,omitempty"`
		SharesLogin string                `json:"shares_login_of,omitempty"`
		Fallback    string                `json:"fallback_every"`
		Last        *provider.UsageRecord `json:"last_reading,omitempty"`
	}
	rows := []row{}
	for _, ins := range all {
		if !provider.UsageSupported(ins.Type) {
			continue
		}
		key := string(ins.Type) + "/" + ins.Name
		p := provider.UsageRecordPolicyOf(ins)
		r := row{
			Provider: key, Recording: enabled && (everyProvider || p.Enabled) && ins.AuthFrom == "" && !ins.Disabled,
			Ticked:   p.Enabled,
			Disabled: ins.Disabled, SharesLogin: ins.AuthFrom,
			Fallback: p.Every.String(),
		}
		if last, ok := provider.LastUsageRecord(key); ok {
			r.Last = &last
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Recording && !rows[j].Recording })
	mode := "off"
	if enabled && everyProvider {
		mode = "all providers"
	} else if enabled {
		mode = "ticked providers only"
	}
	return map[string]any{"recording": mode, "providers": rows}, nil
}

// parseUsageLimitTime reads the since/until forms in loc.
func parseUsageLimitTime(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot read time %q (use YYYY-MM-DD, YYYY-MM-DDTHH:MM or RFC3339)", s)
}

func (h *handlers) usageLimitHistory(c *connector.Ctx) (out any, err error) {
	start := time.Now()
	in := map[string]string{"provider": c.Input("provider"), "since": c.Input("since"), "until": c.Input("until")}
	user, err := requireAdmin(c.Context())
	defer func() { logOp(user, "usage_limit_history", in, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(c.Input("provider"))
	loc := time.Local
	since, err := parseUsageLimitTime(c.Input("since"), loc)
	if err != nil {
		return nil, err
	}
	until, err := parseUsageLimitTime(c.Input("until"), loc)
	if err != nil {
		return nil, err
	}
	if since.IsZero() {
		since = time.Now().Add(-7 * 24 * time.Hour)
	}
	recs, err := provider.ReadUsageRecords(key, since, until, 0)
	if err != nil {
		return nil, err
	}
	group := strings.TrimSpace(c.Input("group_by"))
	if group == "" {
		group = "day"
	}
	res := map[string]any{"provider": key, "since": since, "readings_count": len(recs)}
	if !until.IsZero() {
		res["until"] = until
	}
	if group != "none" {
		res["group_by"] = group
		res["buckets"] = usageLimitBuckets(recs, group, c.InputInt("day_start_hour"), loc)
	}
	if group == "none" || c.InputBool("readings") {
		res["readings"] = recs
	}
	return res, nil
}

// usageLimitWindowUse is one window's movement inside a bucket.
type usageLimitWindowUse struct {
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

type usageLimitBucket struct {
	Start    time.Time             `json:"start"`
	Readings int                   `json:"readings"`
	Errors   int                   `json:"errors,omitempty"`
	Windows  []usageLimitWindowUse `json:"windows"`
}

// usageLimitBuckets folds readings (oldest first) into day or hour
// buckets. The first rise of a bucket is measured from the previous
// bucket's last reading, so buckets add up to the whole range.
func usageLimitBuckets(recs []provider.UsageRecord, group string, dayStartHour int, loc *time.Location) []usageLimitBucket {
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
	var out []usageLimitBucket
	prev := map[string]provider.UsageRecordWindow{}
	for _, r := range recs {
		b := bucketOf(r.TakenAt)
		if len(out) == 0 || !out[len(out)-1].Start.Equal(b) {
			out = append(out, usageLimitBucket{Start: b})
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
				if p, ok := prev[w.Key]; ok && !usageLimitWindowReset(p, w) {
					first = p.Utilization
				}
				cur.Windows = append(cur.Windows, usageLimitWindowUse{Key: w.Key, First: first, Last: first, Max: first})
				i = len(cur.Windows) - 1
			}
			u := &cur.Windows[i]
			if p, ok := prev[w.Key]; ok && usageLimitWindowReset(p, w) {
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

// usageLimitWindowReset reports whether the window reset between two
// readings: its reset time moved on, or its utilization fell.
func usageLimitWindowReset(prev, cur provider.UsageRecordWindow) bool {
	if !prev.ResetsAt.IsZero() && cur.ResetsAt.After(prev.ResetsAt.Add(time.Minute)) {
		return true
	}
	return cur.Utilization+1 < prev.Utilization
}
