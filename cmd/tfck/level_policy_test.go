package main

import "testing"

func TestShowFinding(t *testing.T) {
	for level, want := range map[string]string{"info": "error warning deferred info", "warn": "error warning deferred", "error": "error"} {
		got := ""
		for _, severity := range []string{"error", "warning", "deferred", "info"} {
			if showFinding(severity, level) {
				if got != "" {
					got += " "
				}
				got += severity
			}
		}
		if got != want {
			t.Errorf("%s: %s", level, got)
		}
	}
}
