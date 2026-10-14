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
	start, end := historyRange(historySelection{Range: "7d"}, now, loc)
	if got := time.UnixMilli(*start).In(loc).Format(time.RFC3339); got != "2011-12-25T00:00:00-10:00" {
		t.Fatalf("start = %s", got)
	}
	if got := time.UnixMilli(end).In(loc).Format(time.RFC3339); got != "2012-01-01T00:00:00+14:00" {
		t.Fatalf("end = %s", got)
	}
	// Samoa skipped 2011-12-30, so seven calendar dates hold six buckets.
	interval, edges := historyEdges("7d", start, end, nil, loc)
	if interval != "calendar_day" || len(edges) != 7 {
		t.Fatalf("%s edges = %v", interval, edges)
	}
	if got := time.UnixMilli(edges[5]).In(loc).Format(time.DateOnly); got != "2011-12-31" {
		t.Fatalf("last bucket opens %s", got)
	}
}
