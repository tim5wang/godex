package main

import "testing"

func TestBehaviorReportMeasuresOutcomeImprovement(t *testing.T) {
	report := EvaluateBehavior([]BehaviorCase{
		{ID: "fixed", BaselinePassed: false, WithMemory: true},
		{ID: "stable", BaselinePassed: true, WithMemory: true},
		{ID: "harmful", BaselinePassed: true, WithMemory: false, WrongMemory: true},
	})
	if report.Cases != 3 || report.BaselinePassRate != 2.0/3.0 ||
		report.WithMemoryPassRate != 2.0/3.0 || report.WrongMemoryRate != 1.0/3.0 {
		t.Fatalf("unexpected behavior report: %+v", report)
	}
}
