package main

import (
	"encoding/json"
	"errors"
	"github.com/mkusaka/tfck/internal/analysis"
	"os"
	"strings"
)

func readWaivers(file string) (map[string]string, error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var reasons map[string]string
	if err = json.Unmarshal(b, &reasons); err != nil {
		return nil, err
	}
	for id, reason := range reasons {
		if len(id) != 24 || strings.TrimSpace(reason) == "" {
			return nil, errors.New("expected diagnostic ID and a reason")
		}
	}
	return reasons, nil
}

// A waiver is pinned to an exact diagnostic fingerprint. Never echo free-form
// reasons in machine reports. Incomplete checks cannot be waived.
func waive(r *analysis.Report, file string) error {
	reasons, err := readWaivers(file)
	if err != nil {
		return err
	}
	kept := r.Diagnostics[:0]
	for _, d := range r.Diagnostics {
		if _, ok := reasons[d.ID]; ok && d.Severity != "deferred" {
			r.Suppressed = append(r.Suppressed, d.ID)
			if d.Severity == "error" {
				r.Errors--
			}
			continue
		}
		kept = append(kept, d)
	}
	r.Diagnostics = kept
	return nil
}
