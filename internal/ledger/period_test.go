package ledger

import (
	"testing"
	"time"
)

func TestBoundary(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		anchor, unit string
		k            int
		want         string
	}{
		{"2026-12-02 08:00", "month", 1, "2027-01-02 08:00"},
		{"2026-12-02 08:00", "month", 13, "2028-01-02 08:00"},
		{"2026-12-02 08:00", "month", -12, "2025-12-02 08:00"},
		{"2027-01-31 00:00", "month", 1, "2027-02-28 00:00"}, // clamped to the last day
		{"2027-01-31 00:00", "month", 2, "2027-03-31 00:00"}, // and back to the 31st
		{"2028-01-31 00:00", "month", 1, "2028-02-29 00:00"}, // leap year
		{"2026-12-16 00:00", "day", 3, "2026-12-19 00:00"},
		{"2026-12-14 00:00", "week", 2, "2026-12-28 00:00"},
		{"2026-12-14 00:00", "week", -1, "2026-12-07 00:00"},
	}
	for _, c := range cases {
		if got := boundary(at(c.anchor), c.unit, c.k, loc); !got.Equal(at(c.want)) {
			t.Errorf("boundary(%s, %s, %d) = %s, want %s", c.anchor, c.unit, c.k, got.Format("2006-01-02 15:04"), c.want)
		}
	}
}

func TestPeriodAt(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04:05", s, loc)
		return v
	}
	cases := []struct {
		anchor, unit, t string
		want            int
	}{
		{"2026-12-02 08:00:00", "month", "2026-12-02 08:00:00", 0},
		{"2026-12-02 08:00:00", "month", "2027-01-02 07:59:59", 0},
		{"2026-12-02 08:00:00", "month", "2027-01-02 08:00:00", 1},
		{"2026-12-02 08:00:00", "month", "2026-12-01 00:00:00", -1},
		{"2027-01-31 00:00:00", "month", "2027-02-28 00:00:00", 1},
		{"2027-01-31 00:00:00", "month", "2027-03-30 23:59:59", 1},
		{"2027-01-31 00:00:00", "month", "2027-03-31 00:00:00", 2},
		{"2026-12-16 00:00:00", "day", "2026-12-16 23:59:59", 0},
		{"2026-12-16 00:00:00", "day", "2026-12-18 00:00:00", 2},
		{"2026-12-14 00:00:00", "week", "2026-12-20 23:59:59", 0},
		{"2026-12-14 00:00:00", "week", "2026-12-21 00:00:00", 1},
		{"2026-12-14 00:00:00", "none", "2030-01-01 00:00:00", 0},
	}
	for _, c := range cases {
		if got := periodAt(at(c.anchor), c.unit, at(c.t), loc); got != c.want {
			t.Errorf("periodAt(%s, %s, %s) = %d, want %d", c.anchor, c.unit, c.t, got, c.want)
		}
	}
}
