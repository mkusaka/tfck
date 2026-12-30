package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Check the complete public report. Changes to positions, wording, stable IDs
// and redaction all require review of the same fixture.
func TestQueueReportGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit int
	}{{"symbolic", 0}, {"concrete", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"diagnose", "../../examples/queues", "--offline", "--format", "json", "--schema", "../../internal/provider/testdata/aws-schema.json", "--catalog", "../../internal/provider/testdata/aws-catalog.json"}
			if tc.exit == 1 {
				args = append(args, "--var-file", "sample.inputs")
			}
			var out, errout bytes.Buffer
			if run(args, &out, &errout) != tc.exit || errout.Len() != 0 {
				t.Fatal("unexpected CLI status or stderr")
			}
			want, err := os.ReadFile("testdata/" + tc.name + ".golden.json")
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err = json.Compact(&compact, want); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(compact.Bytes(), bytes.TrimSpace(out.Bytes())) {
				t.Fatal("report differs from reviewed golden fixture")
			}
		})
	}
}
