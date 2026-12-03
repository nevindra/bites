package bites_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

func TestADateIsMadeReadAndWrittenAsYYYYMMDDAndRefusesADayThatDoesNotExist(t *testing.T) {
	d, err := bites.NewDate(2026, time.February, 28)
	if err != nil || d.String() != "2026-02-28" || d.Year() != 2026 || d.Month() != time.February || d.Day() != 28 {
		t.Fatalf("NewDate: %v %v", d, err)
	}
	if _, err := bites.NewDate(2026, time.February, 30); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("2026-02-30: %v", err)
	}
	p, err := bites.ParseDate("2026-02-28")
	if err != nil || p != d || !p.Equal(d) || p.Compare(d) != 0 {
		t.Errorf("ParseDate: %v %v", p, err)
	}
	if _, err := bites.ParseDate("2026-02-28T00:00:00Z"); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("a timestamp: %v", err)
	}
	var u bites.Date
	if !u.IsZero() || u.String() != "0001-01-01" {
		t.Errorf("the zero Date is %v", u)
	}
	if err := u.UnmarshalText([]byte("2026-02-28")); err != nil || u != d {
		t.Errorf("UnmarshalText: %v %v", u, err)
	}
	if b, _ := d.MarshalText(); string(b) != "2026-02-28" || string(d.AppendText([]byte("x"))) != "x2026-02-28" {
		t.Errorf("MarshalText %s", b)
	}
	if err := u.UnmarshalText([]byte("2026-1-3")); !errors.Is(err, bites.ErrInvalidDate) || u != d {
		t.Errorf("a bad text: %v, and the Date became %v", err, u)
	}
}

func TestADateCountsDaysComparesAndHasMidnightOnlyInAZoneItIsGiven(t *testing.T) {
	due, _ := bites.NewDate(2026, time.March, 1)
	today, err := due.AddDays(3)
	if err != nil || today.String() != "2026-03-04" || today.Sub(due) != 3 || !due.Before(today) || !today.After(due) || today.Compare(due) != 1 {
		t.Errorf("AddDays: %v %v", today, err)
	}
	if _, err := due.AddDays(1 << 30); !errors.Is(err, bites.ErrInvalidDate) {
		t.Errorf("past 9999-12-31: %v", err)
	}
	if got := due.In(nil); !got.Equal(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("In(nil) = %v", got)
	}
	jakarta := time.FixedZone("WIB", 7*3600)
	if got := bites.DateOf(time.Date(2026, 3, 3, 1, 0, 0, 0, jakarta)); got.Day() != 3 {
		t.Errorf("DateOf takes the day in the time's own zone: %v", got)
	}
}
