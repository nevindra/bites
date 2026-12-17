package jobs

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// cronSpec is a parsed five-field cron expression used to compute occurrences and catch up missed
// cron periods from bites_jobs_periodic. Syntax validation and refusal messages are still owned by
// job.Cron; this parser mirrors job/cronspec.go's evaluation and DST rules.
type cronSpec struct {
	min       uint64
	hour      uint32
	dom       uint32
	month     uint16
	dow       uint8
	domAny    bool
	dowAny    bool
	everyHour bool
}

const allCronHours = 1<<24 - 1

var cronShortcuts = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var (
	cronMonthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	cronDayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func cutCronWord(s string) (word, rest string) {
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimSpace(s[i:])
}

func parseCronZone(spec string) (*cronSpec, *time.Location, string, error) {
	word, rest := cutCronWord(strings.TrimSpace(spec))
	var zone string
	var found bool
	for _, prefix := range []string{"CRON_TZ=", "TZ="} {
		if z, ok := strings.CutPrefix(word, prefix); ok {
			zone, found = z, true
			break
		}
	}
	if !found || zone == "" || zone == "Local" {
		return nil, nil, "", fmt.Errorf("invalid cron timezone in %q", spec)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, nil, "", err
	}
	s, err := parseCronFields(rest)
	if err != nil {
		return nil, nil, "", err
	}
	return s, loc, strings.TrimSpace(rest), nil
}

func parseCronFields(spec string) (*cronSpec, error) {
	text := strings.TrimSpace(spec)
	if strings.HasPrefix(text, "@") {
		word, _ := cutCronWord(text)
		expanded, ok := cronShortcuts[strings.ToLower(word)]
		if !ok {
			return nil, fmt.Errorf("unknown shortcut %q", text)
		}
		text = expanded
	}
	fields := strings.Fields(text)
	if len(fields) != 5 {
		return nil, fmt.Errorf("expected 5 cron fields, got %d", len(fields))
	}
	s := &cronSpec{}
	var err error
	var bits uint64
	if bits, err = parseCronField(fields[0], false, 0, 59, nil); err != nil {
		return nil, err
	}
	s.min = bits
	if bits, err = parseCronField(fields[1], false, 0, 23, nil); err != nil {
		return nil, err
	}
	s.hour = uint32(bits)
	if bits, err = parseCronField(fields[2], false, 1, 31, nil); err != nil {
		return nil, err
	}
	s.dom = uint32(bits)
	if bits, err = parseCronField(fields[3], false, 1, 12, cronMonthNames); err != nil {
		return nil, err
	}
	s.month = uint16(bits)
	if bits, err = parseCronField(fields[4], true, 0, 7, cronDayNames); err != nil {
		return nil, err
	}
	if bits&(1<<7) != 0 {
		bits = bits&^(1<<7) | 1
	}
	s.dow = uint8(bits)
	s.domAny = strings.HasPrefix(fields[2], "*")
	s.dowAny = strings.HasPrefix(fields[4], "*")
	s.everyHour = s.hour == allCronHours
	return s, nil
}

func parseCronField(field string, isDOW bool, lo, hi int, names []string) (uint64, error) {
	number := func(word string, names []string) (int, error) {
		if names != nil {
			for i, n := range names {
				if strings.EqualFold(word, n) {
					return lo + i, nil
				}
			}
		}
		return strconv.Atoi(word)
	}
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("invalid step %q", stepText)
			}
			step = n
		}
		from, to := lo, hi
		switch {
		case rng == "*":
			if isDOW {
				to = 6
			}
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			x, err := number(a, names)
			if err != nil {
				return 0, err
			}
			y, err := number(b, names)
			if err != nil {
				return 0, err
			}
			from, to = x, y
		default:
			n, err := number(rng, names)
			if err != nil {
				return 0, err
			}
			from, to = n, n
		}
		for v := from; v <= to; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

func (s *cronSpec) dayMatches(t time.Time) bool {
	dom := s.dom&(1<<t.Day()) != 0
	dow := s.dow&(1<<int(t.Weekday())) != 0
	if !s.domAny && !s.dowAny {
		return dom || dow
	}
	return dom && dow
}

func (s *cronSpec) nextWall(w time.Time) (time.Time, bool) {
	t := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute()+1, 0, 0, time.UTC)
	limit := t.AddDate(9, 0, 0)
	for t.Before(limit) {
		switch {
		case s.month&(1<<int(t.Month())) == 0:
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		case !s.dayMatches(t):
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, time.UTC)
		case s.hour&(1<<t.Hour()) == 0:
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, time.UTC)
		case s.min&(1<<t.Minute()) == 0:
			t = t.Add(time.Minute)
		default:
			return t, true
		}
	}
	return time.Time{}, false
}

func cronWall(u time.Time, loc *time.Location) time.Time {
	l := u.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), 0, 0, time.UTC)
}

func cronOffsetAt(u time.Time, loc *time.Location) int {
	_, off := u.In(loc).Zone()
	return off
}

func (s *cronSpec) next(after time.Time, loc *time.Location) (time.Time, bool) {
	if s.everyHour {
		return s.nextByInstant(after, loc)
	}
	w := cronWall(after, loc)
	for range 24*60 + 64 {
		var ok bool
		if w, ok = s.nextWall(w); !ok {
			return time.Time{}, false
		}
		if u := resolveCronWall(w, loc); u.After(after) {
			return u, true
		}
	}
	return time.Time{}, false
}

func resolveCronWall(w time.Time, loc *time.Location) time.Time {
	before, after := w.Add(-36*time.Hour), w.Add(36*time.Hour)
	offA, offB := cronOffsetAt(before, loc), cronOffsetAt(after, loc)
	var first time.Time
	for _, off := range [2]int{offA, offB} {
		u := w.Add(-time.Duration(off) * time.Second)
		if !cronWall(u, loc).Equal(w) {
			continue
		}
		if first.IsZero() || u.Before(first) {
			first = u
		}
	}
	if !first.IsZero() {
		return first
	}
	if offA == offB {
		return w.Add(-time.Duration(offA) * time.Second)
	}
	return firstCronWithOffset(before, after, offB, loc)
}

func firstCronWithOffset(lo, hi time.Time, off int, loc *time.Location) time.Time {
	a, b := lo.Unix(), hi.Unix()
	for b-a > 1 {
		m := a + (b-a)/2
		if cronOffsetAt(time.Unix(m, 0), loc) == off {
			b = m
		} else {
			a = m
		}
	}
	return time.Unix(b, 0).UTC()
}

func (s *cronSpec) nextByInstant(after time.Time, loc *time.Location) (time.Time, bool) {
	cur, inclusive := after, false
	for range 4096 {
		off := cronOffsetAt(cur, loc)
		w := cronWall(cur, loc)
		var ok bool
		if inclusive && cur.In(loc).Second() == 0 && cur.Nanosecond() == 0 {
			w, ok = s.nextWall(w.Add(-time.Minute))
		} else {
			w, ok = s.nextWall(w)
		}
		if !ok {
			return time.Time{}, false
		}
		u := w.Add(-time.Duration(off) * time.Second)
		t, moved := firstCronOffsetChange(cur, u, off, loc)
		if !moved {
			return u, true
		}
		cur, inclusive = t, true
	}
	return time.Time{}, false
}

func firstCronOffsetChange(from, to time.Time, off int, loc *time.Location) (time.Time, bool) {
	prev := from
	for probe := from.Add(24 * time.Hour); ; probe = probe.Add(24 * time.Hour) {
		if probe.After(to) {
			probe = to
		}
		if cronOffsetAt(probe, loc) != off {
			return firstCronWithOffset(prev, probe, cronOffsetAt(probe, loc), loc), true
		}
		if !probe.Before(to) {
			return time.Time{}, false
		}
		prev = probe
	}
}

// latestIn returns the latest occurrence of s strictly after after and at or before now.
func (s *cronSpec) latestIn(after, now time.Time, loc *time.Location) (time.Time, bool) {
	if !now.After(after) {
		return time.Time{}, false
	}
	first, ok := s.next(after, loc)
	if !ok || first.After(now) {
		return time.Time{}, false
	}
	cur := first
	if now.Sub(cur) > 48*time.Hour {
		for span := 48 * time.Hour; ; span *= 2 {
			probe := now.Add(-span)
			if !probe.After(cur) {
				break
			}
			if p, ok := s.next(probe, loc); ok && !p.After(now) {
				cur = p
				break
			}
		}
	}
	for {
		next, ok := s.next(cur, loc)
		if !ok || next.After(now) {
			return cur, true
		}
		cur = next
	}
}
