package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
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

func TestResolveBacktestRevisit(t *testing.T) {
	manual := backtestRevisitFlags{policy: "manual", every: 2 * time.Hour, offset: 30 * time.Minute, everySet: true, offsetSet: true}
	tests := []struct {
		name             string
		flags            backtestRevisitFlags
		noSchedule       bool
		want             *backtest.RevisitSchedule
		wantErrorContain string
	}{
		{name: "zero-delay leaves the schedule alone", flags: backtestRevisitFlags{policy: "zero-delay"}},
		{name: "zero-delay on the legacy grid", flags: backtestRevisitFlags{policy: "zero-delay"}, noSchedule: true},
		{name: "manual", flags: manual, want: &backtest.RevisitSchedule{OffsetSeconds: 1800, EverySeconds: 7200}},
		{name: "manual without an offset starts at the first decision",
			flags: backtestRevisitFlags{policy: "manual", every: time.Hour, everySet: true},
			want:  &backtest.RevisitSchedule{EverySeconds: 3600}},
		// A non-positive interval is Schedule.Resolve's to refuse, with its own message.
		{name: "zero interval passes through", flags: backtestRevisitFlags{policy: "manual", everySet: true},
			want: &backtest.RevisitSchedule{}},
		{name: "unknown policy", flags: backtestRevisitFlags{policy: "sometimes"}, wantErrorContain: "'zero-delay' or 'manual'"},
		{name: "manual on the legacy grid", flags: manual, noSchedule: true, wantErrorContain: "needs a decision schedule"},
		{name: "manual without an interval", flags: backtestRevisitFlags{policy: "manual"}, wantErrorContain: "requires --revisit-every"},
		{name: "interval with zero-delay", flags: backtestRevisitFlags{policy: "zero-delay", every: time.Hour, everySet: true}, wantErrorContain: "apply only to --revisit-policy manual"},
		{name: "offset with zero-delay", flags: backtestRevisitFlags{policy: "zero-delay", offsetSet: true}, wantErrorContain: "apply only to --revisit-policy manual"},
		{name: "sub-second interval", flags: func() backtestRevisitFlags { f := manual; f.every = 1500 * time.Millisecond; return f }(), wantErrorContain: "whole numbers of seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sched *backtest.Schedule
			if !tt.noSchedule {
				sched = &backtest.Schedule{Decisions: []int64{100}, CutoffTS: 400}
			}
			err := resolveBacktestRevisit(tt.flags, sched)
			if tt.wantErrorContain != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrorContain) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErrorContain)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sched != nil && !reflect.DeepEqual(sched.Revisit, tt.want) {
				t.Fatalf("revisit = %+v, want %+v", sched.Revisit, tt.want)
			}
		})
	}
}

func TestResolveBacktestLiquidation(t *testing.T) {
	both := backtestLiquidationFlags{atTS: 300, window: 2 * time.Hour, atSet: true, windowSet: true}
	tests := []struct {
		name             string
		flags            backtestLiquidationFlags
		noSchedule       bool
		want             *backtest.LiquidationSchedule
		wantErrorContain string
	}{
		{name: "none declared", flags: backtestLiquidationFlags{}},
		{name: "none declared on the legacy grid", flags: backtestLiquidationFlags{}, noSchedule: true},
		{name: "declared", flags: both, want: &backtest.LiquidationSchedule{AtTS: 300, WindowSeconds: 7200}},
		{name: "time without a window", flags: backtestLiquidationFlags{atTS: 300, atSet: true}, wantErrorContain: "go together"},
		{name: "window without a time", flags: backtestLiquidationFlags{window: time.Hour, windowSet: true}, wantErrorContain: "go together"},
		{name: "on the legacy grid", flags: both, noSchedule: true, wantErrorContain: "needs a decision schedule"},
		{name: "sub-second window", flags: func() backtestLiquidationFlags { f := both; f.window = 1500 * time.Millisecond; return f }(), wantErrorContain: "whole number of seconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sched *backtest.Schedule
			if !tt.noSchedule {
				sched = &backtest.Schedule{Decisions: []int64{100}, CutoffTS: 400}
			}
			err := resolveBacktestLiquidation(tt.flags, sched)
			if tt.wantErrorContain != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErrorContain) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErrorContain)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sched != nil && !reflect.DeepEqual(sched.Liquidation, tt.want) {
				t.Fatalf("liquidation = %+v, want %+v", sched.Liquidation, tt.want)
			}
		})
	}
}
