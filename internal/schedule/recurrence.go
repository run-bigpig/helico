// Package schedule calculates recurrence times using the desktop's local clock rules.
package schedule

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

// Recurrence describes a routine's persisted local clock schedule.
type Recurrence struct {
	Kind  string `json:"kind"`
	Every int    `json:"every,omitempty"`
	Time  string `json:"time,omitempty"`
	Days  []int  `json:"days,omitempty"`
}

// ClockPattern matches the 24-hour HH:MM format used for local times.
const ClockPattern = `^([01]\d|2[0-3]):[0-5]\d$`

var clockPattern = regexp.MustCompile(ClockPattern)

// Valid reports whether the recurrence kind and its parameters are supported.
func (schedule Recurrence) Valid() bool {
	switch schedule.Kind {
	case "manual":
		return true
	case "hourly":
		return slices.Contains([]int{1, 2, 3, 4, 6, 8, 12}, schedule.Every)
	case "daily", "weekdays":
		return clockPattern.MatchString(schedule.Time)
	case "weekly":
		return clockPattern.MatchString(schedule.Time) && len(schedule.Days) >= 1 && len(schedule.Days) <= 7 &&
			!slices.ContainsFunc(schedule.Days, func(day int) bool { return day < 0 || day > 6 })
	default:
		return false
	}
}

// Next returns the first occurrence strictly after at as Unix milliseconds.
// It uses at's time zone and returns nil for manual or invalid recurrences.
func (schedule Recurrence) Next(at time.Time) *int64 {
	return schedule.occurrence(at, true)
}

// Latest returns the last occurrence at or before at as Unix milliseconds.
// It uses at's time zone and returns nil for manual or invalid recurrences.
func (schedule Recurrence) Latest(at time.Time) *int64 {
	return schedule.occurrence(at, false)
}

func (schedule Recurrence) occurrence(at time.Time, later bool) *int64 {
	if schedule.Kind == "manual" || !schedule.Valid() {
		return nil
	}
	step := 1
	if !later {
		step = -1
	}
	for days := 0; days <= 14; days++ {
		date := at.AddDate(0, 0, days*step)
		if schedule.Kind == "hourly" {
			for index := 0; index < 24/schedule.Every; index++ {
				hour := index * schedule.Every
				if !later {
					hour = 24 - (index+1)*schedule.Every
				}
				candidate := routineLocalTime(date, hour, 0)
				if candidate.After(at) == later {
					return new(candidate.UnixMilli())
				}
			}
			continue
		}
		var hour, minute int
		_, _ = fmt.Sscanf(schedule.Time, "%02d:%02d", &hour, &minute)
		candidate := routineLocalTime(date, hour, minute)
		weekday := int(candidate.Weekday())
		if schedule.Kind == "weekdays" && (weekday == 0 || weekday == 6) ||
			schedule.Kind == "weekly" && !slices.Contains(schedule.Days, weekday) {
			continue
		}
		if candidate.After(at) == later {
			return new(candidate.UnixMilli())
		}
	}
	return nil
}

// Use the earlier instant when a wall time occurs twice and advance by
// the clock change when it is skipped. These are JavaScript Date's choices.
func routineLocalTime(date time.Time, hour, minute int) time.Time {
	location := date.Location()
	wall := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, time.UTC)
	var earliest, later time.Time
	for _, delta := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		_, offset := wall.Add(delta).In(location).Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second).In(location)
		sameClock := candidate.Day() == date.Day() && candidate.Hour() == hour && candidate.Minute() == minute
		if sameClock && (earliest.IsZero() || candidate.Before(earliest)) {
			earliest = candidate
		}
		if later.IsZero() || candidate.After(later) {
			later = candidate
		}
	}
	if !earliest.IsZero() {
		return earliest
	}
	return later
}
