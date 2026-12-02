package domain

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestValidatePolicy(t *testing.T) {
	valid := ResourcePolicy{
		CancellationNoticeSeconds: 7200,
		MinDurationSeconds:        3600,
		MaxDurationSeconds:        7200,
		SlotDurationSeconds:       3600,
	}
	if err := ValidatePolicy(valid); err != nil {
		t.Fatalf("expected valid policy, got %v", err)
	}
	invalidCases := []ResourcePolicy{
		{CancellationNoticeSeconds: -1, MinDurationSeconds: 60, MaxDurationSeconds: 60, SlotDurationSeconds: 60},
		{CancellationNoticeSeconds: 0, MinDurationSeconds: 30, MaxDurationSeconds: 60, SlotDurationSeconds: 60},
		{CancellationNoticeSeconds: 0, MinDurationSeconds: 3600, MaxDurationSeconds: 1800, SlotDurationSeconds: 1800},
		{CancellationNoticeSeconds: 0, MinDurationSeconds: 60, MaxDurationSeconds: 3600, SlotDurationSeconds: 90},
		{CancellationNoticeSeconds: 0, MinDurationSeconds: 1800, MaxDurationSeconds: 3600, SlotDurationSeconds: 600},
		{CancellationNoticeSeconds: 0, MinDurationSeconds: 600, MaxDurationSeconds: 1800, SlotDurationSeconds: 3600},
	}
	for i, tc := range invalidCases {
		if err := ValidatePolicy(tc); err == nil {
			t.Fatalf("case %d: expected error for policy %+v", i, tc)
		}
	}
}

func TestValidateScheduleRules(t *testing.T) {
	if inv, pol := ValidateScheduleRules([]WeeklyScheduleRule{
		{DayOfWeek: 1, StartLocalTime: "08:00", EndLocalTime: "12:00"},
		{DayOfWeek: 1, StartLocalTime: "12:00", EndLocalTime: "18:00"},
	}); inv || pol {
		t.Fatalf("contiguous rules must be valid, got inv=%v pol=%v", inv, pol)
	}
	if inv, _ := ValidateScheduleRules([]WeeklyScheduleRule{
		{DayOfWeek: 1, StartLocalTime: "12:00", EndLocalTime: "12:00"},
	}); !inv {
		t.Fatal("equal start/end must be invalidInterval")
	}
	if _, pol := ValidateScheduleRules([]WeeklyScheduleRule{
		{DayOfWeek: 1, StartLocalTime: "08:00", EndLocalTime: "13:00"},
		{DayOfWeek: 1, StartLocalTime: "12:00", EndLocalTime: "18:00"},
	}); !pol {
		t.Fatal("overlapping rules must be policyViolation")
	}
}

func TestComputeAvailabilityAndSlotValidation(t *testing.T) {
	loc, err := ValidateTimeZone("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	policy := ResourcePolicy{
		CancellationNoticeSeconds: 7200,
		MinDurationSeconds:        3600,
		MaxDurationSeconds:        7200,
		SlotDurationSeconds:       3600,
	}
	// 2026-11-10 is Tuesday (ISO weekday 2). Chile summer time is UTC-3.
	rules := []WeeklyScheduleRule{
		{DayOfWeek: 2, StartLocalTime: "18:00", EndLocalTime: "22:00"}, // 21:00Z..01:00Z
	}
	from := time.Date(2026, 11, 10, 21, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 11, 1, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	busy := []Interval{
		{
			Start: time.Date(2026, 11, 10, 22, 0, 0, 0, time.UTC),
			End:   time.Date(2026, 11, 10, 23, 0, 0, 0, time.UTC),
		},
	}

	avail := ComputeAvailability(loc, policy, rules, busy, from, to, now)
	if len(avail.Slots) != 3 {
		t.Fatalf("expected 3 slots, got %d: %+v", len(avail.Slots), avail.Slots)
	}
	if len(avail.Windows) != 2 {
		t.Fatalf("expected 2 merged windows, got %d: %+v", len(avail.Windows), avail.Windows)
	}

	// Valid aligned slot
	if !IsValidSlotForResource(loc, policy, rules,
		time.Date(2026, 11, 10, 21, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 10, 22, 0, 0, 0, time.UTC),
	) {
		t.Fatal("expected 21:00Z-22:00Z to be a valid slot")
	}
	// Misaligned slot (21:30Z-22:30Z) must be rejected
	if IsValidSlotForResource(loc, policy, rules,
		time.Date(2026, 11, 10, 21, 30, 0, 0, time.UTC),
		time.Date(2026, 11, 10, 22, 30, 0, 0, time.UTC),
	) {
		t.Fatal("expected misaligned slot to be rejected")
	}
}

func TestCanModifyOrCancelBoundaries(t *testing.T) {
	start := time.Date(2026, 11, 10, 22, 0, 0, 0, time.UTC)
	// Exact deadline (inclusive) -> allowed
	if started, closed := CanModifyOrCancel(start, 7200, start.Add(-2*time.Hour)); started || closed {
		t.Fatalf("exact deadline must be allowed, got started=%v closed=%v", started, closed)
	}
	// 1ns past deadline -> window closed
	if started, closed := CanModifyOrCancel(start, 7200, start.Add(-2*time.Hour+time.Nanosecond)); started || !closed {
		t.Fatalf("past deadline must be closed, got started=%v closed=%v", started, closed)
	}
	// Notice = 0 at exact start -> already started
	if started, closed := CanModifyOrCancel(start, 0, start); !started || closed {
		t.Fatalf("exact start with notice 0 must be alreadyStarted, got started=%v closed=%v", started, closed)
	}
}
