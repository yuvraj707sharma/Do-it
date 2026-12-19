package timeutil

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	LocIST               = time.FixedZone("IST", 5*3600+1800)
	hhmmClockRegex       = regexp.MustCompile(`(?i)\b(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\b`)
	inDurationRegex      = regexp.MustCompile(`(?i)^(?:in\s+)?(\d+)\s*(s|sec|secs|second|seconds|m|min|mins|minute|minutes|h|hr|hrs|hour|hours|d|day|days)\b`)
	isoDateRegex         = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})(?:[T\s](\d{1,2}):(\d{2})(?::(\d{2}))?)?\b`)
	bareHHMMNoTZRegex    = regexp.MustCompile(`(?i)^(\d{1,2})(?::(\d{2}))?\s*(am|pm)$`)
	bare24HourClockRegex = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)
)

// ResolveTZ returns the user's configured time.Location, defaulting to IST (+05:30).
func ResolveTZ(tzName string) *time.Location {
	if clean := strings.TrimSpace(tzName); clean != "" {
		if loc, err := time.LoadLocation(clean); err == nil {
			return loc
		}
	}
	return LocIST
}

// ParseDueText deterministically parses RFC3339 timestamps, relative durations, ISO dates,
// and natural-language expressions ("tomorrow 9:00", "tomorrow morning", "today 5pm", "next monday")
// in the user's configured timezone. Returns UTC time and true on success.
func ParseDueText(dueText string, now time.Time, tzName string) (time.Time, bool) {
	rawTrimmed := strings.TrimSpace(dueText)
	if rawTrimmed == "" {
		return time.Time{}, false
	}
	loc := ResolveTZ(tzName)
	if now.IsZero() {
		now = time.Now()
	}
	localNow := now.In(loc)

	// 1. Exact RFC3339 / RFC3339Nano
	if t, err := time.Parse(time.RFC3339Nano, rawTrimmed); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, rawTrimmed); err == nil {
		return t.UTC(), true
	}

	raw := strings.ToLower(rawTrimmed)

	// 2. Relative duration ("in 2 mins", "30 mins", "in 2 hours", "1d")
	if m := inDurationRegex.FindStringSubmatch(raw); len(m) == 3 {
		n, _ := strconv.Atoi(m[1])
		unit := m[2]
		if n > 0 {
			switch {
			case strings.HasPrefix(unit, "s"):
				return localNow.Add(time.Duration(n) * time.Second).UTC(), true
			case strings.HasPrefix(unit, "m"):
				return localNow.Add(time.Duration(n) * time.Minute).UTC(), true
			case strings.HasPrefix(unit, "h"):
				return localNow.Add(time.Duration(n) * time.Hour).UTC(), true
			case strings.HasPrefix(unit, "d"):
				return localNow.AddDate(0, 0, n).UTC(), true
			}
		}
	}

	// 3. Explicit ISO-like YYYY-MM-DD[ HH:MM[:SS]] in user TZ
	if m := isoDateRegex.FindStringSubmatch(rawTrimmed); len(m) > 1 {
		if parsedDay, err := time.ParseInLocation("2006-01-02", m[1], loc); err == nil {
			hr, mn, sc := 9, 0, 0
			if m[2] != "" {
				hr, _ = strconv.Atoi(m[2])
				mn, _ = strconv.Atoi(m[3])
				if m[4] != "" {
					sc, _ = strconv.Atoi(m[4])
				}
			}
			return time.Date(parsedDay.Year(), parsedDay.Month(), parsedDay.Day(), hr, mn, sc, 0, loc).UTC(), true
		}
	}

	// 4. Bare clock like "5pm", "5:30 PM", or "17:00"
	if m := bareHHMMNoTZRegex.FindStringSubmatch(raw); len(m) == 4 {
		h, _ := strconv.Atoi(m[1])
		mn := 0
		if m[2] != "" {
			mn, _ = strconv.Atoi(m[2])
		}
		if m[3] == "pm" && h < 12 {
			h += 12
		} else if m[3] == "am" && h == 12 {
			h = 0
		}
		if h >= 0 && h <= 23 && mn >= 0 && mn <= 59 {
			t := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), h, mn, 0, 0, loc)
			if !t.After(localNow) {
				t = t.AddDate(0, 0, 1)
			}
			return t.UTC(), true
		}
	}
	if m := bare24HourClockRegex.FindStringSubmatch(raw); len(m) == 3 {
		h, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		t := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), h, mn, 0, 0, loc)
		if !t.After(localNow) {
			t = t.AddDate(0, 0, 1)
		}
		return t.UTC(), true
	}

	// 5. Common explicit human formats ("02 Jan 2006 15:04", "Jan 2, 2006 3:04 PM", "2006/01/02 15:04")
	for _, layout := range []string{"2006/01/02 15:04", "02 Jan 2006 15:04", "Jan 2, 2006 3:04 PM"} {
		if t, err := time.ParseInLocation(layout, rawTrimmed, loc); err == nil {
			return t.UTC(), true
		}
	}

	// 6. Natural day + optional time/part-of-day ("tomorrow 9:00", "tomorrow morning", "today 5pm", "next monday")
	extractExplicitHour := func(s string, defaultH, defaultM int) (int, int, bool) {
		stripped := strings.ReplaceAll(s, "in ", "")
		for _, m := range hhmmClockRegex.FindAllStringSubmatch(stripped, -1) {
			h, err := strconv.Atoi(m[1])
			if err != nil || h > 23 {
				continue
			}
			mn := 0
			if m[2] != "" {
				mn, _ = strconv.Atoi(m[2])
			}
			ampm := strings.ToLower(m[3])
			hasColon := m[2] != ""
			if ampm == "pm" && h < 12 {
				h += 12
			} else if ampm == "am" && h == 12 {
				h = 0
			} else if ampm == "" && !hasColon {
				// Bare integer like "in 2" without am/pm or :mm unless preceded by "at"
				if !strings.Contains(stripped, "at "+m[1]) {
					continue
				}
			}
			if mn >= 0 && mn < 60 {
				return h, mn, true
			}
		}
		return defaultH, defaultM, false
	}

	baseDate := localNow
	matchedDay := false
	switch {
	case strings.Contains(raw, "day after tomorrow"):
		baseDate = localNow.AddDate(0, 0, 2)
		matchedDay = true
	case strings.Contains(raw, "tomorrow") || strings.Contains(raw, "tmrw"):
		baseDate = localNow.AddDate(0, 0, 1)
		matchedDay = true
	case strings.Contains(raw, "today") || strings.Contains(raw, "tonight") || strings.Contains(raw, "this evening"):
		matchedDay = true
	case strings.Contains(raw, "next week"):
		baseDate = localNow.AddDate(0, 0, 7)
		matchedDay = true
	default:
		weekdays := map[string]time.Weekday{
			"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday,
			"wednesday": time.Wednesday, "thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
		}
		for name, wd := range weekdays {
			if strings.Contains(raw, name) {
				daysAhead := (int(wd) - int(localNow.Weekday()) + 7) % 7
				if daysAhead == 0 || strings.Contains(raw, "next ") {
					daysAhead += 7
				}
				baseDate = localNow.AddDate(0, 0, daysAhead)
				matchedDay = true
				break
			}
		}
	}

	defH, defM := 9, 0
	hasTimePart := false
	switch {
	case strings.Contains(raw, "morning"):
		defH, defM, hasTimePart = 8, 30, true
	case strings.Contains(raw, "afternoon"):
		defH, defM, hasTimePart = 14, 0, true
	case strings.Contains(raw, "evening"):
		defH, defM, hasTimePart = 18, 30, true
	case strings.Contains(raw, "tonight") || strings.Contains(raw, "night"):
		defH, defM, hasTimePart = 21, 0, true
	}
	hr, mn, explicitClock := extractExplicitHour(raw, defH, defM)
	if explicitClock {
		hasTimePart = true
	}
	if !matchedDay && !hasTimePart {
		return time.Time{}, false
	}

	target := time.Date(baseDate.Year(), baseDate.Month(), baseDate.Day(), hr, mn, 0, 0, loc)
	if !matchedDay && !target.After(localNow) {
		target = target.AddDate(0, 0, 1)
	}
	return target.UTC(), true
}
