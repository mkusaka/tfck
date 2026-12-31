package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestVersionMatchesChangelog(t *testing.T) {
	var out, stderr bytes.Buffer
	if got := runIn([]string{"version"}, &out, &stderr); got != 0 || out.String() != "tfck "+version+"\n" {
		t.Fatal(got, out.String(), stderr.String())
	}
	log, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	_, heading, _ := strings.Cut(string(log), "\n## ")
	if !strings.HasPrefix(heading, version+"\n") {
		t.Fatal("the newest CHANGELOG heading differs from the version")
	}
}
