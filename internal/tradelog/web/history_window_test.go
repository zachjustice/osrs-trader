package web

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestHistoryWindowFollowsSavedZoneAcrossSkippedMidnight(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Apia")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2011, 12, 31, 12, 0, 0, 0, loc).UnixMilli()
	start, end, dates := historyWindow(now, loc)
	if dates[5] != "2011-12-30" || dates[6] != "2011-12-31" {
		t.Fatalf("dates = %v", dates)
	}
	if got := time.UnixMilli(end).In(loc).Format(time.RFC3339); got != "2012-01-01T00:00:00+14:00" {
		t.Fatalf("end = %s", got)
	}
	if start >= end {
		t.Fatalf("invalid window %d..%d", start, end)
	}
	if skipped := firstInstantOfDate(time.Date(2011, 12, 30, 0, 0, 0, 0, time.UTC), loc); skipped != firstInstantOfDate(time.Date(2011, 12, 31, 0, 0, 0, 0, time.UTC), loc) {
		t.Fatalf("skipped date has a nonempty interval")
	}
}
