package domain

import (
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ResourcePolicy mirrors the temporal rules applied to new reservations on a resource.
type ResourcePolicy struct {
	CancellationNoticeSeconds int64
	MinDurationSeconds        int64
	MaxDurationSeconds        int64
	SlotDurationSeconds       int64
}

// WeeklyScheduleRule defines a recurring opening window in the resource's IANA time zone.
// DayOfWeek uses ISO-8601 numbering (1 = Monday .. 7 = Sunday).
type WeeklyScheduleRule struct {
	DayOfWeek      int
	StartLocalTime string
	EndLocalTime   string
}

// AvailabilityResult contains merged free windows and fixed-duration bookable slots.
type AvailabilityResult struct {
	Windows []Interval
	Slots   []Interval
}

// ValidateTimeZone parses an IANA time zone name and rejects empty or implicit local zones.
func ValidateTimeZone(tz string) (*time.Location, error) {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" || trimmed == "Local" {
		return nil, errors.New("zona horaria IANA inválida")
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, err
	}
	return loc, nil
}

// ValidatePolicy enforces the contract invariants on ResourcePolicy.
func ValidatePolicy(p ResourcePolicy) error {
	if p.CancellationNoticeSeconds < 0 {
		return errors.New("cancellationNoticeSeconds debe ser mayor o igual a 0")
	}
	if p.MinDurationSeconds < 60 {
		return errors.New("minDurationSeconds debe ser al menos 60")
	}
	if p.MaxDurationSeconds < p.MinDurationSeconds {
		return errors.New("maxDurationSeconds debe ser mayor o igual a minDurationSeconds")
	}
	if p.SlotDurationSeconds < 60 || p.SlotDurationSeconds%60 != 0 {
		return errors.New("slotDurationSeconds debe ser múltiplo de 60 y al menos 60")
	}
	if p.SlotDurationSeconds < p.MinDurationSeconds || p.SlotDurationSeconds > p.MaxDurationSeconds {
		return errors.New("slotDurationSeconds debe estar dentro de [minDurationSeconds, maxDurationSeconds]")
	}
	return nil
}

// ValidateScheduleRules checks rule intervals and rejects overlapping rules on the same day.
// Returns (invalidInterval, policyViolation).
func ValidateScheduleRules(rules []WeeklyScheduleRule) (bool, bool) {
	byDay := make(map[int][]WeeklyScheduleRule)
	for _, r := range rules {
		if r.DayOfWeek < 1 || r.DayOfWeek > 7 {
			return false, true
		}
		if !validLocalClock(r.StartLocalTime) || !validLocalClock(r.EndLocalTime) {
			return true, false
		}
		if r.StartLocalTime >= r.EndLocalTime {
			return true, false
		}
		byDay[r.DayOfWeek] = append(byDay[r.DayOfWeek], r)
	}
	for _, dayRules := range byDay {
		sort.Slice(dayRules, func(i, j int) bool {
			return dayRules[i].StartLocalTime < dayRules[j].StartLocalTime
		})
		for i := 1; i < len(dayRules); i++ {
			if dayRules[i-1].EndLocalTime > dayRules[i].StartLocalTime {
				return false, true
			}
		}
	}
	return false, false
}

// ComputeAvailability computes availableWindows and availableSlots for [from, to)
// in the resource's IANA time zone, subtracting busy intervals (closures + confirmed reservations).
func ComputeAvailability(
	loc *time.Location,
	policy ResourcePolicy,
	rules []WeeklyScheduleRule,
	busy []Interval,
	from, to, now time.Time,
) AvailabilityResult {
	result := AvailabilityResult{
		Windows: []Interval{},
		Slots:   []Interval{},
	}
	fromUTC := from.UTC()
	toUTC := to.UTC()
	nowUTC := now.UTC()
	if !fromUTC.Before(toUTC) || policy.SlotDurationSeconds < 60 || policy.SlotDurationSeconds%60 != 0 {
		return result
	}
	step := time.Duration(policy.SlotDurationSeconds) * time.Second

	firstLocal := fromUTC.In(loc)
	lastLocal := toUTC.In(loc)
	startDate := time.Date(firstLocal.Year(), firstLocal.Month(), firstLocal.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	endDate := time.Date(lastLocal.Year(), lastLocal.Month(), lastLocal.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	for day := startDate; !day.After(endDate); day = day.AddDate(0, 0, 1) {
		weekday := isoWeekday(day.Weekday())
		for _, rule := range rules {
			if rule.DayOfWeek != weekday {
				continue
			}
			opening, ok1 := localClockToInstant(day.Year(), day.Month(), day.Day(), rule.StartLocalTime, loc)
			closing, ok2 := localClockToInstant(day.Year(), day.Month(), day.Day(), rule.EndLocalTime, loc)
			if !ok1 || !ok2 || !opening.Before(closing) {
				continue
			}
			winStart := maxTime(opening, fromUTC)
			winEnd := minTime(closing, toUTC)
			if !winStart.Before(winEnd) {
				continue
			}
			windows := []Interval{{Start: winStart.UTC(), End: winEnd.UTC()}}
			for _, b := range busy {
				windows = subtractInterval(windows, b)
			}
			result.Windows = append(result.Windows, windows...)

			// Anchor slots to each configured opening, never to the first free minute after a collision.
			for at := opening; !at.Add(step).After(closing); at = at.Add(step) {
				slotEnd := at.Add(step)
				if at.Before(winStart) || slotEnd.After(winEnd) || !at.After(nowUTC) {
					continue
				}
				if overlapsAny(at, slotEnd, busy) {
					continue
				}
				if !isUnambiguousInstant(at, loc) || !isUnambiguousInstant(slotEnd, loc) {
					continue
				}
				result.Slots = append(result.Slots, Interval{Start: at.UTC(), End: slotEnd.UTC()})
			}
		}
	}

	sort.Slice(result.Slots, func(i, j int) bool {
		if result.Slots[i].Start.Equal(result.Slots[j].Start) {
			return result.Slots[i].End.Before(result.Slots[j].End)
		}
		return result.Slots[i].Start.Before(result.Slots[j].Start)
	})

	result.Windows = mergeIntervals(result.Windows)
	return result
}

// IsValidSlotForResource validates that [startAt, endAt) matches a fixed-duration slot
// aligned to a weekly schedule opening in the resource's IANA time zone.
func IsValidSlotForResource(
	loc *time.Location,
	policy ResourcePolicy,
	rules []WeeklyScheduleRule,
	startAt, endAt time.Time,
) bool {
	startUTC := startAt.UTC()
	endUTC := endAt.UTC()
	if !startUTC.Before(endUTC) {
		return false
	}
	step := time.Duration(policy.SlotDurationSeconds) * time.Second
	if step < time.Minute || endUTC.Sub(startUTC) != step {
		return false
	}
	if !isUnambiguousInstant(startUTC, loc) || !isUnambiguousInstant(endUTC, loc) {
		return false
	}
	localStart := startUTC.In(loc)
	weekday := isoWeekday(localStart.Weekday())
	for _, rule := range rules {
		if rule.DayOfWeek != weekday {
			continue
		}
		opening, ok1 := localClockToInstant(localStart.Year(), localStart.Month(), localStart.Day(), rule.StartLocalTime, loc)
		closing, ok2 := localClockToInstant(localStart.Year(), localStart.Month(), localStart.Day(), rule.EndLocalTime, loc)
		if !ok1 || !ok2 || !opening.Before(closing) {
			continue
		}
		if startUTC.Before(opening) || endUTC.After(closing) {
			continue
		}
		if startUTC.Sub(opening)%step == 0 {
			return true
		}
	}
	return false
}

// IntervalCoveredBySchedule reports whether [startAt, endAt) is fully contained within
// the union of recurring opening rules interpreted in loc.
func IntervalCoveredBySchedule(loc *time.Location, rules []WeeklyScheduleRule, startAt, endAt time.Time) bool {
	startUTC := startAt.UTC()
	endUTC := endAt.UTC()
	if !startUTC.Before(endUTC) {
		return false
	}
	firstLocal := startUTC.In(loc)
	lastLocal := endUTC.In(loc)
	startDate := time.Date(firstLocal.Year(), firstLocal.Month(), firstLocal.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	endDate := time.Date(lastLocal.Year(), lastLocal.Month(), lastLocal.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	var openWindows []Interval
	for day := startDate; !day.After(endDate); day = day.AddDate(0, 0, 1) {
		weekday := isoWeekday(day.Weekday())
		for _, rule := range rules {
			if rule.DayOfWeek != weekday {
				continue
			}
			opening, ok1 := localClockToInstant(day.Year(), day.Month(), day.Day(), rule.StartLocalTime, loc)
			closing, ok2 := localClockToInstant(day.Year(), day.Month(), day.Day(), rule.EndLocalTime, loc)
			if !ok1 || !ok2 || !opening.Before(closing) {
				continue
			}
			openWindows = append(openWindows, Interval{Start: opening.UTC(), End: closing.UTC()})
		}
	}
	for _, w := range mergeIntervals(openWindows) {
		if !startUTC.Before(w.Start) && !endUTC.After(w.End) {
			return true
		}
	}
	return false
}

// CanModifyOrCancel evaluates the start boundary and inclusive cancellation deadline.
// At the exact start instant, modification/cancellation is never allowed even if noticeSeconds == 0.
func CanModifyOrCancel(startAt time.Time, noticeSeconds int64, now time.Time) (alreadyStarted bool, windowClosed bool) {
	if !now.Before(startAt) {
		return true, false
	}
	deadline := startAt.Add(-time.Duration(noticeSeconds) * time.Second)
	if now.After(deadline) {
		return false, true
	}
	return false, false
}

func validLocalClock(hhmm string) bool {
	if len(hhmm) != 5 || hhmm[2] != ':' {
		return false
	}
	parsed, err := time.Parse("15:04", hhmm)
	return err == nil && parsed.Format("15:04") == hhmm
}

func localClockToInstant(year int, month time.Month, day int, hhmm string, loc *time.Location) (time.Time, bool) {
	if !validLocalClock(hhmm) {
		return time.Time{}, false
	}
	hh, _ := strconv.Atoi(hhmm[:2])
	mm, _ := strconv.Atoi(hhmm[3:])
	t := time.Date(year, month, day, hh, mm, 0, 0, loc)
	y2, m2, d2 := t.Date()
	h2, min2, _ := t.Clock()
	if y2 != year || m2 != month || d2 != day || h2 != hh || min2 != mm {
		return time.Time{}, false
	}
	if !isUnambiguousInstant(t, loc) {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func isUnambiguousInstant(instant time.Time, loc *time.Location) bool {
	local := instant.In(loc)
	y, m, d := local.Date()
	h, min, sec := local.Clock()
	for _, delta := range []time.Duration{-time.Hour, time.Hour} {
		other := instant.Add(delta).In(loc)
		oy, om, od := other.Date()
		oh, omin, osec := other.Clock()
		if oy == y && om == m && od == d && oh == h && omin == min && osec == sec {
			return false
		}
	}
	return true
}

func isoWeekday(w time.Weekday) int {
	if w == time.Sunday {
		return 7
	}
	return int(w)
}

func subtractInterval(windows []Interval, blocked Interval) []Interval {
	if !blocked.Start.Before(blocked.End) {
		return windows
	}
	out := make([]Interval, 0, len(windows))
	for _, w := range windows {
		if !w.Start.Before(blocked.End) || !w.End.After(blocked.Start) {
			out = append(out, w)
			continue
		}
		if w.Start.Before(blocked.Start) {
			out = append(out, Interval{Start: w.Start, End: blocked.Start.UTC()})
		}
		if w.End.After(blocked.End) {
			out = append(out, Interval{Start: blocked.End.UTC(), End: w.End})
		}
	}
	return out
}

func overlapsAny(start, end time.Time, busy []Interval) bool {
	for _, b := range busy {
		if b.Start.Before(end) && b.End.After(start) {
			return true
		}
	}
	return false
}

func mergeIntervals(windows []Interval) []Interval {
	if len(windows) == 0 {
		return []Interval{}
	}
	sort.Slice(windows, func(i, j int) bool {
		if windows[i].Start.Equal(windows[j].Start) {
			return windows[i].End.Before(windows[j].End)
		}
		return windows[i].Start.Before(windows[j].Start)
	})
	merged := []Interval{windows[0]}
	for _, w := range windows[1:] {
		last := &merged[len(merged)-1]
		if !w.Start.After(last.End) {
			if w.End.After(last.End) {
				last.End = w.End
			}
		} else {
			merged = append(merged, w)
		}
	}
	return merged
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
