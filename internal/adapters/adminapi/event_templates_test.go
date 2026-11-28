package adminapi

import (
	"testing"
	"time"
)

func TestNextWeeklyOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name, now                      string
		day                            int
		start, end, wantStart, wantEnd string
	}{
		{"later today", "2026-11-28T13:59:59Z", 6, "17:00", "19:00", "2026-11-28T17:00:00+03:00", "2026-11-28T19:00:00+03:00"},
		{"start already reached", "2026-11-28T14:00:00Z", 6, "17:00", "19:00", "2026-12-05T17:00:00+03:00", "2026-12-05T19:00:00+03:00"},
		{"overnight into new year", "2026-12-30T22:55:00Z", 4, "23:30", "01:00", "2026-12-31T23:30:00+03:00", "2027-01-01T01:00:00+03:00"},
		{"sunday in Moscow", "2026-11-28T21:00:00Z", 7, "00:05", "01:00", "2026-11-29T00:05:00+03:00", "2026-11-29T01:00:00+03:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			occurrence, err := (weeklySchedule{Weekday: tc.day, StartTime: tc.start, EndTime: tc.end}).nextOccurrence(now)
			if err != nil || occurrence.StartsAt.Format(time.RFC3339) != tc.wantStart || occurrence.EndsAt.Format(time.RFC3339) != tc.wantEnd {
				t.Fatalf("got %+v: %v", occurrence, err)
			}
		})
	}
}
