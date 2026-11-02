package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/backtest"
)

func TestResolveBacktestSchedule(t *testing.T) {
	generator := backtestScheduleFlags{startTS: 100, step: time.Hour, count: 3, cutoffTS: 20_000,
		startSet: true, stepSet: true, countSet: true, cutoffTSIsSet: true}
	tests := []struct {
		name             string
		flags            backtestScheduleFlags
		want             *backtest.Schedule
		wantErrorContain string
	}{
		{name: "no schedule is the legacy grid", flags: backtestScheduleFlags{}},
		{name: "explicit list", flags: backtestScheduleFlags{decisionTS: "100, 200,300", cutoffTS: 400, explicitSet: true, cutoffTSIsSet: true},
			want: &backtest.Schedule{Decisions: []int64{100, 200, 300}, CutoffTS: 400}},
		{name: "generator", flags: generator,
			want: &backtest.Schedule{Every: &backtest.ScheduleEvery{StartTS: 100, StepSeconds: 3600, Count: 3}, CutoffTS: 20_000}},
		// A non-positive step is passed through for Schedule.Resolve to refuse
		// with its own message, not rewritten here.
		{name: "negative step passes through", flags: func() backtestScheduleFlags { f := generator; f.step = -time.Hour; return f }(),
			want: &backtest.Schedule{Every: &backtest.ScheduleEvery{StartTS: 100, StepSeconds: -3600, Count: 3}, CutoffTS: 20_000}},
		{name: "cutoff alone", flags: backtestScheduleFlags{cutoffTS: 400, cutoffTSIsSet: true}, wantErrorContain: "--cutoff-ts needs a decision schedule"},
		{name: "no cutoff", flags: backtestScheduleFlags{decisionTS: "100", explicitSet: true}, wantErrorContain: "--cutoff-ts is required"},
		{name: "bad timestamp", flags: backtestScheduleFlags{decisionTS: "100,soon", explicitSet: true, cutoffTSIsSet: true}, wantErrorContain: `got "soon"`},
		{name: "partial generator", flags: func() backtestScheduleFlags { f := generator; f.countSet = false; return f }(), wantErrorContain: "go together"},
		{name: "sub-second step", flags: func() backtestScheduleFlags { f := generator; f.step = 1500 * time.Millisecond; return f }(), wantErrorContain: "whole number of seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveBacktestSchedule(tt.flags)
			if tt.wantErrorContain != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrorContain) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErrorContain)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("schedule = %+v, want %+v", got, tt.want)
			}
		})
	}
}
