package bites

import (
	"time"

	"github.com/nevindra/bites/internal/wire"
)

// Date is a calendar date: a year, a month and a day with no time of day and no zone (ADR 0042).
// It is read from YYYY-MM-DD in a path, query, header, cookie or Form field and a JSON body, written the same way, and described
// as type string, format date. A text that is not a calendar day (a timestamp, 2026-02-30, a year
// outside 1 to 9999, 2026-1-3) is a 400 saying "expected a date as YYYY-MM-DD", which never holds
// the client's value. It is decoded where it lies and costs no allocation.
//
// The zero Date is 0001-01-01, as the zero time.Time is that day. A Date is comparable with ==.
// It has no instant, so there is no Time method: In names the zone when one is needed, and month
// arithmetic goes through In and time.Time.AddDate, where the choice is visible. Make one with
// NewDate, DateOf or ParseDate.
type Date struct{ d wire.Date }

// ErrInvalidDate is the error NewDate, ParseDate, Date.AddDays and Date.UnmarshalText return. Its
// text, "expected a date as YYYY-MM-DD", is fixed, so a Check method may return it and it reaches
// the client without the client's value.
var ErrInvalidDate = wire.ErrInvalidDate

// NewDate returns the Date of a year (1 to 9999), a month and a day, or ErrInvalidDate for a day
// that does not exist. Nothing is normalised: NewDate(2026, 2, 30) is an error, where time.Date
// would answer 2 March.
func NewDate(year int, month time.Month, day int) (Date, error) {
	d, err := wire.NewDate(year, month, day)
	return Date{d}, err
}

// DateOf returns the calendar day t falls on in t's own location: 01:00 on the 3rd in Jakarta is
// the 3rd, though it is the 2nd in UTC. A year outside 1 to 9999 gives the zero Date.
func DateOf(t time.Time) Date { return Date{wire.DateOf(t)} }

// ParseDate reads YYYY-MM-DD, or returns ErrInvalidDate. A timestamp is an error, not its day.
func ParseDate(s string) (Date, error) {
	d, err := wire.ParseDate(s)
	return Date{d}, err
}

// Year returns the year, 1 to 9999.
func (d Date) Year() int { return d.d.Year() }

// Month returns the month.
func (d Date) Month() time.Month { return d.d.Month() }

// Day returns the day of the month, 1 to 31.
func (d Date) Day() int { return d.d.Day() }

// In returns midnight at the start of d in loc, or in UTC when loc is nil.
func (d Date) In(loc *time.Location) time.Time { return d.d.In(loc) }

// IsZero reports whether d is the zero Date, 0001-01-01.
func (d Date) IsZero() bool { return d.d.IsZero() }

// Before reports whether d is earlier than u.
func (d Date) Before(u Date) bool { return d.d.Before(u.d) }

// After reports whether d is later than u.
func (d Date) After(u Date) bool { return d.d.After(u.d) }

// Equal reports whether d and u are the same day, as d == u does.
func (d Date) Equal(u Date) bool { return d.d.Equal(u.d) }

// Compare returns -1, 0 or +1 as d is before, the same as, or after u.
func (d Date) Compare(u Date) int { return d.d.Compare(u.d) }

// AddDays returns the date n days after d, before it when n is negative. A result outside
// 0001-01-01 to 9999-12-31 is ErrInvalidDate, not a panic, since n may come from a client.
func (d Date) AddDays(n int) (Date, error) {
	v, err := d.d.AddDays(n)
	return Date{v}, err
}

// Sub returns the number of days from u to d, positive when d is later, so a due date's lateness
// is today.Sub(due).
func (d Date) Sub(u Date) int { return d.d.Sub(u.d) }

// String returns YYYY-MM-DD.
func (d Date) String() string { return d.d.String() }

// AppendText appends YYYY-MM-DD to b, as MarshalText writes it.
func (d Date) AppendText(b []byte) []byte { return d.d.AppendText(b) }

// MarshalText returns YYYY-MM-DD.
func (d Date) MarshalText() ([]byte, error) { return d.d.MarshalText() }

// UnmarshalText reads YYYY-MM-DD, or returns ErrInvalidDate and leaves d as it was.
func (d *Date) UnmarshalText(b []byte) error { return d.d.UnmarshalText(b) }
