package ledger

import "time"

// Period k of a category runs from boundary(k) up to boundary(k+1). Period 0 starts at the anchor.
// Calendar steps are taken in loc, so a monthly period that starts on the 2nd at 08:00 keeps doing so.
func boundary(anchor time.Time, unit string, k int, loc *time.Location) time.Time {
	a := anchor.In(loc)
	switch unit {
	case "day":
		return a.AddDate(0, 0, k)
	case "week":
		return a.AddDate(0, 0, 7*k)
	case "month":
		year, month, day := a.Date()
		index := int(month) - 1 + k
		year += floorDiv(index, 12)
		month = time.Month(index-12*floorDiv(index, 12)) + 1
		// A period anchored on the 31st starts on the last day of shorter months.
		if last := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day(); day > last {
			day = last
		}
		return time.Date(year, month, day, a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), loc)
	}
	return a
}

// periodAt is the period that contains t: the largest k with boundary(k) <= t. It is negative before the anchor.
func periodAt(anchor time.Time, unit string, t time.Time, loc *time.Location) int {
	var k int
	switch unit {
	case "day":
		k = int(t.Sub(anchor).Hours() / 24)
	case "week":
		k = int(t.Sub(anchor).Hours() / (24 * 7))
	case "month":
		a, b := anchor.In(loc), t.In(loc)
		k = (b.Year()-a.Year())*12 + int(b.Month()) - int(a.Month())
	default:
		return 0
	}
	for !boundary(anchor, unit, k+1, loc).After(t) {
		k++
	}
	for boundary(anchor, unit, k, loc).After(t) {
		k--
	}
	return k
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
