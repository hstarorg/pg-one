package pgbackrest

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ScheduleSpec struct {
	WeekDays  []int  `json:"weekDays"`  // 0=Sunday .. 6=Saturday
	LocalTime string `json:"localTime"` // "HH:MM" in 24-hour format
	Timezone  string `json:"timezone"`  // IANA timezone, e.g. "Asia/Shanghai" or "America/New_York"
}

type ValidatedSchedule struct {
	WeekDays  []int
	Hour      int
	Minute    int
	LocalTime string
	Timezone  string
	Location  *time.Location
}

func ValidateScheduleSpec(spec ScheduleSpec) (*ValidatedSchedule, error) {
	tz := strings.TrimSpace(spec.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid IANA timezone %q: %w", tz, err)
	}

	hour, minute, err := parseHHMM(spec.LocalTime)
	if err != nil {
		return nil, err
	}

	if len(spec.WeekDays) == 0 {
		return nil, errors.New("weekDays must specify at least one day of the week (0=Sunday..6=Saturday)")
	}
	seen := make(map[int]bool, len(spec.WeekDays))
	days := make([]int, 0, len(spec.WeekDays))
	for _, d := range spec.WeekDays {
		if d < 0 || d > 6 {
			return nil, fmt.Errorf("weekDay %d out of range (must be 0..6)", d)
		}
		if !seen[d] {
			seen[d] = true
			days = append(days, d)
		}
	}
	sort.Ints(days)

	return &ValidatedSchedule{
		WeekDays:  days,
		Hour:      hour,
		Minute:    minute,
		LocalTime: fmt.Sprintf("%02d:%02d", hour, minute),
		Timezone:  tz,
		Location:  loc,
	}, nil
}

// NextRunAt computes the next scheduled UTC instant strictly after `after`.
//
// DST rules (per spec 4.3):
//   - Spring-forward nonexistent local wall clock (e.g. 02:30 on US spring DST day):
//     time.Date normalizes nonexistent wall times to a different Hour/Minute;
//     that day's nonexistent slot is skipped and calculation advances to the next matching day.
//   - Fall-back repeated local wall clock (e.g. 01:30 occurring twice on US autumn DST day):
//     triggers at most once on that calendar date (specifically the first occurrence if
//     strictly after `after`; once that calendar day's slot has passed or been triggered,
//     the second occurrence on the same local calendar date is never scheduled).
func NextRunAt(spec ScheduleSpec, after time.Time) (time.Time, error) {
	vs, err := ValidateScheduleSpec(spec)
	if err != nil {
		return time.Time{}, err
	}

	dayAllowed := make(map[time.Weekday]bool, len(vs.WeekDays))
	for _, d := range vs.WeekDays {
		dayAllowed[time.Weekday(d)] = true
	}

	localAfter := after.In(vs.Location)
	startYear, startMonth, startDay := localAfter.Date()

	// Search up to 15 days ahead (covers any 7-day cycle even if a DST spring-forward skips one week's day).
	for offset := 0; offset <= 15; offset++ {
		anchorNoon := time.Date(startYear, startMonth, startDay+offset, 12, 0, 0, 0, vs.Location)
		y, m, d := anchorNoon.Date()
		wd := anchorNoon.Weekday()
		if !dayAllowed[wd] {
			continue
		}

		candidate, exists := firstValidWallTimeOnDate(y, m, d, vs.Hour, vs.Minute, vs.Location)
		if !exists {
			// Nonexistent local time due to DST spring-forward -> skip this calendar day.
			continue
		}
		if candidate.After(after) {
			return candidate.UTC(), nil
		}
	}

	return time.Time{}, errors.New("unable to locate next valid schedule slot within search horizon")
}

func firstValidWallTimeOnDate(year int, month time.Month, day, hour, minute int, loc *time.Location) (time.Time, bool) {
	cand := time.Date(year, month, day, hour, minute, 0, 0, loc)
	cy, cm, cd := cand.Date()
	if cy != year || cm != month || cd != day || cand.Hour() != hour || cand.Minute() != minute {
		return time.Time{}, false
	}
	// On fall-back days where HH:MM occurs twice (first in DST, then 1h later in standard time),
	// Go's time.Date selects the first occurrence in most cases, verify whethercand - 1h also maps
	// to the exact same local calendar date and HH:MM; if so, prefer the earlier instant so a day
	// triggers once at the first occurrence and never re-triggers an hour later.
	earlier := cand.Add(-1 * time.Hour).In(loc)
	ey, em, ed := earlier.Date()
	if ey == year && em == month && ed == day && earlier.Hour() == hour && earlier.Minute() == minute {
		return earlier, true
	}
	return cand, true
}

func parseHHMM(raw string) (int, int, error) {
	trimmed := strings.TrimSpace(raw)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, 0, errors.New("localTime must use 24-hour HH:MM format (e.g. 02:30)")
	}
	hour, err := strconv.Atoi(parts[0])
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, errors.New("localTime hour must be between 00 and 23")
	}
	minute, err := strconv.Atoi(parts[1])
	if err != nil || minute < 0 || minute > 59 {
		return 0, 0, errors.New("localTime minute must be between 00 and 59")
	}
	return hour, minute, nil
}
