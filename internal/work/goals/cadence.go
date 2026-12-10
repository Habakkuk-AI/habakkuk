package goals

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

var weekdays = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

// Cadence turns a goal's check-in cadence into the cron expression its
// schedule runs on. It takes daily, weekly (Monday 09:00), "daily 08:30",
// a day and a time ("mon 09:00", "thursday 16:00"), or a 5-field cron
// expression. Check-ins come at most once every MinInterval.
func Cadence(spec string, loc *time.Location) (string, error) {
	s := strings.ToLower(strings.Join(strings.Fields(spec), " "))
	var out string
	switch {
	case s == "daily":
		out = "0 9 * * *"
	case s == "weekly":
		out = "0 9 * * 1"
	case strings.HasPrefix(s, "daily "):
		h, m, err := clock(strings.TrimPrefix(s, "daily "))
		if err != nil {
			return "", err
		}
		out = fmt.Sprintf("%d %d * * *", m, h)
	case len(strings.Fields(s)) == 2:
		f := strings.Fields(s)
		day, ok := weekday(f[0])
		if !ok {
			return "", fmt.Errorf("check-in %q: want daily, weekly, a day and time (\"mon 09:00\") or a cron expression", spec)
		}
		h, m, err := clock(f[1])
		if err != nil {
			return "", err
		}
		out = fmt.Sprintf("%d %d * * %d", m, h, day)
	case len(strings.Fields(s)) == 5:
		out = s
	default:
		return "", fmt.Errorf("check-in %q: want daily, weekly, a day and time (\"mon 09:00\") or a cron expression", spec)
	}
	if loc == nil {
		loc = time.Local
	}
	sched, err := parser.Parse("CRON_TZ=" + loc.String() + " " + out)
	if err != nil {
		return "", fmt.Errorf("check-in %q: %w", spec, err)
	}
	// The gap between check-ins, over the next few weeks.
	at := time.Now()
	prev := sched.Next(at)
	for i := 0; i < 60; i++ {
		next := sched.Next(prev)
		if next.IsZero() {
			break
		}
		if next.Sub(prev) < MinInterval {
			return "", fmt.Errorf("check-in %q runs more often than every %s; for that, use a schedule", spec, MinInterval)
		}
		prev = next
	}
	return out, nil
}

func weekday(s string) (int, bool) {
	if len(s) < 3 {
		return 0, false
	}
	n, ok := weekdays[s[:3]]
	if !ok || (len(s) > 3 && !strings.HasSuffix(s, "day")) {
		return 0, false
	}
	return n, true
}

// clock reads "09:00" or "9:30".
func clock(s string) (int, int, error) {
	hh, mm, ok := strings.Cut(s, ":")
	h, err1 := strconv.Atoi(hh)
	m, err2 := strconv.Atoi(mm)
	if !ok || err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("time %q: want HH:MM", s)
	}
	return h, m, nil
}

// ParseDue reads a due date (YYYY-MM-DD) as the end of that day in loc.
// "" is no due date.
func ParseDue(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "none" {
		return time.Time{}, nil
	}
	if loc == nil {
		loc = time.Local
	}
	d, err := time.ParseInLocation("2006-01-02", s, loc)
	if err != nil {
		return time.Time{}, errors.New("due date: want YYYY-MM-DD")
	}
	return d.AddDate(0, 0, 1).Add(-time.Second), nil
}

// num prints a number without trailing zeros; "" for none.
func num(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}

// amount prints a value with thousands separators and its unit when the
// unit is money ("$13,900"), else the number and the unit.
func amount(v float64, unit string) string {
	n := strconv.FormatFloat(v, 'f', -1, 64)
	if v == float64(int64(v)) && (v >= 1000 || v <= -1000) {
		n = thousands(int64(v))
	}
	u := strings.ToUpper(unit)
	if strings.HasPrefix(u, "USD") || strings.HasPrefix(u, "CAD") || strings.HasPrefix(u, "$") {
		return "$" + n
	}
	if unit == "" {
		return n
	}
	return n + " " + unit
}

func thousands(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatInt(v, 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
