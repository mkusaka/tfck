package analysis

import (
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

// A provider check counts as run only if every resource of the file had it.
func TestUnusedIgnoreNeedsTheProvider(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	const known = "resource \"aws_sqs_queue\" \"a\" {\n delay_seconds = 1\n}\n"
	const other = "resource \"other_thing\" \"b\" {}\n"
	for _, tc := range []struct {
		code, resources string
		want            bool
	}{
		{"TFCK-V001", known, true},
		{"TFCK-V001", known + other, false},
		{"TFCK-V001", other + known, false},
		{"TFCK-V007", known, true},
		{"TFCK-V007", "resource \"aws_sqs_queue\" \"a\" {}\n", false},
		{"TFCK_RANGE", known, true},
		{"TFCK-V010", known, false},
		{"TFCK_LIFECYCLE_PATH", known, true},
	} {
		opt := snapshot(t, tc.resources+"locals {} # tfck:ignore "+tc.code)
		opt.Provider = reg
		if got := found(t, opt, "TFCK_IGNORE") != ""; got != tc.want {
			t.Errorf("%s %s: got %t", tc.code, tc.resources, got)
		}
	}
}
