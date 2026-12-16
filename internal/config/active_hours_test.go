package config

import (
	"testing"
	"time"
)

func TestParseActiveHoursDeepSeekOffPeak(t *testing.T) {
	sched, err := ParseActiveHours("16:30-00:30 UTC")
	if err != nil {
		t.Fatalf("ParseActiveHours failed: %v", err)
	}
	if sched == nil {
		t.Fatalf("expected non-nil schedule")
	}

	cases := []struct {
		ts     string
		active bool
		next   string
	}{
		{"2026-06-15T16:29:00Z", false, "2026-06-15T16:30:00Z"},
		{"2026-06-15T16:30:00Z", true, ""},
		{"2026-06-15T23:59:00Z", true, ""},
		{"2026-06-16T00:00:00Z", true, ""},
		{"2026-06-16T00:29:00Z", true, ""},
		{"2026-06-16T00:30:00Z", false, "2026-06-16T16:30:00Z"},
		{"2026-06-16T12:00:00Z", false, "2026-06-16T16:30:00Z"},
	}

	for _, tc := range cases {
		now, _ := time.Parse(time.RFC3339, tc.ts)
		if got := sched.IsActive(now); got != tc.active {
			t.Errorf("IsActive(%s) = %v, want %v", tc.ts, got, tc.active)
		}
		next := sched.NextActiveAt(now)
		if tc.active {
			if !next.IsZero() {
				t.Errorf("NextActiveAt(%s) = %v, want zero", tc.ts, next)
			}
		} else {
			wantNext, _ := time.Parse(time.RFC3339, tc.next)
			if !next.Equal(wantNext) {
				t.Errorf("NextActiveAt(%s) = %v, want %v", tc.ts, next, wantNext)
			}
		}
	}
}

func TestParseActiveHoursMultipleWindowsAndOffsets(t *testing.T) {
	sched, err := ParseActiveHours("00:00-06:00, 18:00-24:00 +03:00")
	if err != nil {
		t.Fatalf("ParseActiveHours failed: %v", err)
	}
	// 15:30 UTC == 18:30 +03:00 -> active
	inWin, _ := time.Parse(time.RFC3339, "2026-06-15T15:30:00Z")
	if !sched.IsActive(inWin) {
		t.Fatalf("expected 18:30 +03:00 to be active")
	}
	// 09:00 UTC == 12:00 +03:00 -> inactive, opens at 18:00 +03:00 (15:00 UTC)
	outWin, _ := time.Parse(time.RFC3339, "2026-06-15T09:00:00Z")
	if sched.IsActive(outWin) {
		t.Fatalf("expected 12:00 +03:00 to be inactive")
	}
	wantNext, _ := time.Parse(time.RFC3339, "2026-06-15T15:00:00Z")
	if got := sched.NextActiveAt(outWin); !got.Equal(wantNext) {
		t.Fatalf("NextActiveAt = %v, want %v", got, wantNext)
	}
}

func TestParseActiveHoursEmptyAndInvalid(t *testing.T) {
	sched, err := ParseActiveHours("   ")
	if err != nil || sched != nil {
		t.Fatalf("expected (nil, nil) for blank spec, got (%v, %v)", sched, err)
	}
	if !sched.IsActive(time.Now()) {
		t.Fatalf("nil schedule must always be active")
	}

	invalids := []string{
		"16:30",
		"16:30-16:30 UTC",
		"25:00-01:00 UTC",
		"10:00-12:00 Not/A_Real_Zone",
		"UTC",
	}
	for _, bad := range invalids {
		if _, err := ParseActiveHours(bad); err == nil {
			t.Errorf("expected error for invalid active_hours %q", bad)
		}
	}
}

func TestMergeDiscoveredModelsReplacesStaleWebChatModels(t *testing.T) {
	acct := AccountConfig{
		ID:              "gemini-web-default",
		Kind:            KindWebChat,
		Backend:         "gemini-web",
		Name:            "default",
		AvailableModels: []string{"4-hydrogen", "4-neon", "auto", "gemini-2.5-flash", "gemini-2.5-pro", "hydrogen", "neon", "thinking-level"},
		Models:          []string{"4-hydrogen", "4-neon", "gemini-2.5-flash", "neon", "thinking-level"},
		DisabledModels:  []string{"auto", "gemini-2.5-pro"},
	}

	acct.MergeDiscoveredModels([]string{"auto", "4-hydrogen", "4-neon"})

	if len(acct.AvailableModels) != 3 {
		t.Fatalf("expected 3 available models after live webchat sync, got %v", acct.AvailableModels)
	}
	if len(acct.Models) != 2 || acct.Models[0] != "4-hydrogen" || acct.Models[1] != "4-neon" {
		t.Fatalf("expected [4-hydrogen 4-neon] enabled (auto kept disabled), got %v", acct.Models)
	}
	if len(acct.DisabledModels) != 1 || acct.DisabledModels[0] != "auto" {
		t.Fatalf("expected stale disabled model pruned, got %v", acct.DisabledModels)
	}
}

func TestDeepSeekOffPeakHours(t *testing.T) {
	schedule, err := ParseActiveHours(DeepSeekOffPeakHours)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		wantActive bool
		now        string
		opens      string
	}{
		{true, "2026-12-16T00:59:59Z", ""},
		{false, "2026-12-16T01:00:00Z", "2026-12-16T04:00:00Z"},
		{true, "2026-12-16T04:00:00Z", ""},
		{false, "2026-12-16T06:00:00Z", "2026-12-16T10:00:00Z"},
		{true, "2026-12-16T10:00:00Z", ""},
		{true, "2026-12-19T08:00:00Z", ""},
		{true, "2027-01-01T08:00:00Z", ""},
		{false, "2027-01-04T08:00:00Z", "2027-01-04T10:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		if err != nil {
			t.Fatal(err)
		}
		if got := schedule.IsActive(now); got != tc.wantActive {
			t.Errorf("IsActive(%s) = %t, want %t", tc.now, got, tc.wantActive)
		}
		next := schedule.NextActiveAt(now)
		if (tc.opens == "" && !next.IsZero()) || (tc.opens != "" && next.Format(time.RFC3339) != tc.opens) {
			t.Errorf("NextActiveAt(%s) = %v, want %q", tc.now, next, tc.opens)
		}
	}
}
