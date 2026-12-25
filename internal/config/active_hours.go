package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bberka/agentpassage/internal/usage"
)

// TimeWindow represents a daily [StartMin, EndMin) window in minutes since
// midnight (0..1440). When StartMin > EndMin the window wraps past midnight
// (e.g. 16:30-00:30 UTC).
type TimeWindow struct {
	StartMin int
	EndMin   int
}

// DeepSeekOffPeakHours follows the direct DeepSeek API's discounted hours.
const DeepSeekOffPeakHours = "deepseek-off-peak"

// ActiveHoursSchedule restricts an account to configured time windows.
type ActiveHoursSchedule struct {
	Raw     string
	Windows []TimeWindow
	Loc     *time.Location
}

// ParseActiveHours parses an active_hours specification such as:
//   - "deepseek-off-peak" (DeepSeek billing schedule)
//   - "16:30-00:30 UTC" (wraps midnight)
//   - "22:00-06:00" (local timezone)
//   - "09:00-17:00 America/New_York"
//   - "00:00-06:00, 16:30-24:00 UTC"
//   - "16:30-00:30 +03:00"
//
// An empty string returns (nil, nil), meaning the account is always active.
func ParseActiveHours(spec string) (*ActiveHoursSchedule, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}

	if strings.EqualFold(spec, DeepSeekOffPeakHours) {
		return &ActiveHoursSchedule{
			Raw: DeepSeekOffPeakHours,
			Loc: time.UTC,
			// These openings also determine NextActiveAt during a peak window.
			Windows: []TimeWindow{{0, 60}, {4 * 60, 6 * 60}, {10 * 60, 24 * 60}},
		}, nil
	}

	loc := time.Local
	windowsPart := spec

	// Check if the trailing whitespace-separated token is a timezone (not a time range).
	if idx := strings.LastIndexAny(spec, " \t"); idx >= 0 {
		candidateTZ := strings.TrimSpace(spec[idx+1:])
		if candidateTZ != "" && !looksLikeTimeRange(candidateTZ) {
			parsedLoc, err := parseScheduleLocation(candidateTZ)
			if err != nil {
				return nil, fmt.Errorf("invalid active_hours timezone %q: %w", candidateTZ, err)
			}
			loc = parsedLoc
			windowsPart = strings.TrimSpace(spec[:idx])
		}
	}

	if windowsPart == "" {
		return nil, fmt.Errorf("invalid active_hours %q: missing HH:MM-HH:MM window", spec)
	}

	parts := strings.Split(windowsPart, ",")
	windows := make([]TimeWindow, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		w, err := parseTimeWindow(p)
		if err != nil {
			return nil, fmt.Errorf("invalid active_hours %q: %w", spec, err)
		}
		windows = append(windows, w)
	}
	if len(windows) == 0 {
		return nil, fmt.Errorf("invalid active_hours %q: no time windows found", spec)
	}

	return &ActiveHoursSchedule{
		Raw:     spec,
		Windows: windows,
		Loc:     loc,
	}, nil
}

// IsDeepSeekModel reports whether a model ID (plain or vendor-prefixed,
// e.g. "deepseek-chat" or "deepseek/deepseek-v4.1-flash") is a DeepSeek model.
func IsDeepSeekModel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return false
	}
	if strings.HasPrefix(low, "deepseek/") || strings.HasPrefix(low, "deepseek-") || low == "deepseek" {
		return true
	}
	if idx := strings.LastIndex(low, "/"); idx >= 0 && idx+1 < len(low) {
		tail := low[idx+1:]
		return strings.HasPrefix(tail, "deepseek-") || tail == "deepseek"
	}
	return false
}

// AppliesTo reports whether this schedule restricts a request for upstreamModel
// on backend. Standard time windows restrict the whole account; "deepseek-off-peak"
// restricts the whole account for pure DeepSeek accounts, and only DeepSeek models
// on multi-vendor accounts (such as vercel-token-pass or openrouter).
func (s *ActiveHoursSchedule) AppliesTo(backend, upstreamModel string) bool {
	if s == nil {
		return false
	}
	if s.Raw != DeepSeekOffPeakHours || strings.EqualFold(strings.TrimSpace(backend), "deepseek") || strings.TrimSpace(upstreamModel) == "" {
		return true
	}
	return IsDeepSeekModel(upstreamModel)
}

// BlocksWholeAccount reports whether this schedule blocks every model on acct.
func (s *ActiveHoursSchedule) BlocksWholeAccount(acct *AccountConfig) bool {
	if s == nil {
		return false
	}
	if s.Raw != DeepSeekOffPeakHours || acct == nil || strings.EqualFold(strings.TrimSpace(acct.Backend), "deepseek") {
		return true
	}
	if len(acct.Models) == 0 {
		return false
	}
	for _, m := range acct.Models {
		if !IsDeepSeekModel(m) {
			return false
		}
	}
	return true
}

// IsActive reports whether now falls inside any configured window.
// A nil schedule is always active.
func (s *ActiveHoursSchedule) IsActive(now time.Time) bool {
	if s == nil || len(s.Windows) == 0 {
		return true
	}
	if s.Raw == DeepSeekOffPeakHours {
		return !usage.DeepSeekPeak(now)
	}
	t := now.In(s.location())
	m := t.Hour()*60 + t.Minute()
	for _, w := range s.Windows {
		if w.contains(m) {
			return true
		}
	}
	return false
}

// NextActiveAt returns the earliest time strictly after now when any window
// opens. If the schedule is nil or already active at now, it returns the zero time.
func (s *ActiveHoursSchedule) NextActiveAt(now time.Time) time.Time {
	if s == nil || len(s.Windows) == 0 || s.IsActive(now) {
		return time.Time{}
	}
	loc := s.location()
	t := now.In(loc)
	y, mo, d := t.Date()

	var earliest time.Time
	for _, w := range s.Windows {
		h, mi := w.StartMin/60, w.StartMin%60
		cand := time.Date(y, mo, d, h, mi, 0, 0, loc)
		if !cand.After(t) {
			cand = time.Date(y, mo, d+1, h, mi, 0, 0, loc)
		}
		if earliest.IsZero() || cand.Before(earliest) {
			earliest = cand
		}
	}
	return earliest
}

func (s *ActiveHoursSchedule) location() *time.Location {
	if s != nil && s.Loc != nil {
		return s.Loc
	}
	return time.Local
}

func (w TimeWindow) contains(minuteOfDay int) bool {
	if w.StartMin < w.EndMin {
		return minuteOfDay >= w.StartMin && minuteOfDay < w.EndMin
	}
	// Overnight wrap-around window (e.g. 16:30-00:30).
	return minuteOfDay >= w.StartMin || minuteOfDay < w.EndMin
}

func looksLikeTimeRange(tok string) bool {
	return strings.Count(tok, ":") == 2 && strings.Contains(tok, "-")
}

func parseTimeWindow(s string) (TimeWindow, error) {
	dash := strings.IndexByte(s, '-')
	if dash <= 0 || dash >= len(s)-1 {
		return TimeWindow{}, fmt.Errorf("expected HH:MM-HH:MM, got %q", s)
	}
	startMin, err := parseClockMinutes(strings.TrimSpace(s[:dash]), false)
	if err != nil {
		return TimeWindow{}, err
	}
	endMin, err := parseClockMinutes(strings.TrimSpace(s[dash+1:]), true)
	if err != nil {
		return TimeWindow{}, err
	}
	if startMin == endMin {
		return TimeWindow{}, fmt.Errorf("window %q has identical start and end times", s)
	}
	return TimeWindow{StartMin: startMin, EndMin: endMin}, nil
}

func parseClockMinutes(s string, allow24 bool) (int, error) {
	colon := strings.IndexByte(s, ':')
	if colon <= 0 || colon >= len(s)-1 {
		return 0, fmt.Errorf("expected HH:MM, got %q", s)
	}
	h, err := strconv.Atoi(s[:colon])
	if err != nil {
		return 0, fmt.Errorf("invalid hour in %q", s)
	}
	m, err := strconv.Atoi(s[colon+1:])
	if err != nil {
		return 0, fmt.Errorf("invalid minute in %q", s)
	}
	if allow24 && h == 24 && m == 0 {
		return 24 * 60, nil
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("time %q out of range (00:00-23:59)", s)
	}
	return h*60 + m, nil
}

func parseScheduleLocation(tz string) (*time.Location, error) {
	upper := strings.ToUpper(strings.TrimSpace(tz))
	switch upper {
	case "UTC", "GMT", "Z":
		return time.UTC, nil
	case "LOCAL":
		return time.Local, nil
	}

	// Support fixed offsets like "+03:00", "-05:00", "UTC+3", "UTC-05:30".
	offStr := upper
	offStr = strings.TrimPrefix(offStr, "UTC")
	offStr = strings.TrimPrefix(offStr, "GMT")
	if len(offStr) >= 2 && (offStr[0] == '+' || offStr[0] == '-') {
		sign := 1
		if offStr[0] == '-' {
			sign = -1
		}
		rest := offStr[1:]
		var h, m int
		var err error
		if idx := strings.IndexByte(rest, ':'); idx >= 0 {
			h, err = strconv.Atoi(rest[:idx])
			if err == nil {
				m, err = strconv.Atoi(rest[idx+1:])
			}
		} else {
			h, err = strconv.Atoi(rest)
		}
		if err == nil && h >= 0 && h <= 14 && m >= 0 && m <= 59 {
			return time.FixedZone(tz, sign*(h*3600+m*60)), nil
		}
	}

	return time.LoadLocation(tz)
}
