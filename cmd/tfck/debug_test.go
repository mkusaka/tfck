package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/analysis"
)

type traceEnvelope struct {
	Version string          `json:"schema_version"`
	Nodes   []analysis.Node `json:"nodes"`
	Query   *analysis.Node  `json:"query"`
	Report  analysis.Report `json:"report"`
}

func (trace traceEnvelope) find(t *testing.T, addr string, instance int) analysis.Node {
	t.Helper()
	for _, n := range trace.Nodes {
		if n.Address == addr && n.Instance == instance {
			return n
		}
	}
	t.Fatalf("missing trace node %q instance %d", addr, instance)
	return analysis.Node{}
}

// Check the documented field inventory and enums without relying on omitted
// JSON fields decoding to their zero values in the Go node struct.
func verifyTraceShape(t *testing.T, data []byte) {
	t.Helper()
	src, err := os.ReadFile("../../docs/debug.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	type objectSpec struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	var schema struct {
		objectSpec
		Defs map[string]objectSpec `json:"$defs"`
	}
	if err := json.Unmarshal(src, &schema); err != nil {
		t.Fatal(err)
	}
	check := func(spec objectSpec, obj map[string]any) {
		t.Helper()
		for _, name := range spec.Required {
			if _, ok := obj[name]; !ok {
				t.Errorf("missing %s", name)
			}
		}
		for name, value := range obj {
			prop, ok := spec.Properties[name]
			if !ok {
				t.Errorf("unexpected field %s", name)
			}
			if len(prop.Enum) > 0 {
				text, ok := value.(string)
				if !ok || !slices.Contains(prop.Enum, text) {
					t.Errorf("invalid %s", name)
				}
			}
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	check(schema.objectSpec, doc)
	for _, node := range doc["nodes"].([]any) {
		check(schema.Defs["node"], node.(map[string]any))
	}
	if query := doc["query"]; query != nil {
		check(schema.Defs["node"], query.(map[string]any))
	}
}

func readTrace(t *testing.T, wantExit int, args ...string) traceEnvelope {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := runIn(append(args, "--offline"), &out, &stderr); code != wantExit || stderr.Len() > 0 {
		t.Fatalf("exit=%d, want %d", code, wantExit)
	}
	verifyTraceShape(t, out.Bytes())
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	var trace traceEnvelope
	if err := decoder.Decode(&trace); err != nil {
		t.Fatal(err)
	}
	if trace.Version != "1.0" || trace.Report.Version != trace.Version {
		t.Fatal("inconsistent schema version")
	}
	for _, n := range trace.Nodes {
		if !filepath.IsLocal(n.Range.File) || strings.Contains(n.Range.File, "\\") || n.Range.Line < 1 || n.Range.Column < 1 || n.Type == "" || !slices.IsSorted(n.Dependencies) {
			t.Fatal("invalid node metadata")
		}
		if n.Sensitive && (n.Type != "redacted" || n.Nullability != "redacted" || n.Origin != "") {
			t.Fatal("sensitive metadata exposed")
		}
	}
	return trace
}

func TestDebugQueues(t *testing.T) {
	const resource = "aws_sqs_queue.this."
	for _, mode := range []string{"symbolic", "concrete"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{"debug", "../../examples/queues", "--mode", mode, "--schema", "../../internal/provider/testdata/aws-schema.json", "--catalog", "../../internal/provider/testdata/aws-catalog.json"}
			symbolic := mode == "symbolic"
			origin, wantExit, count := "symbolic_input", 0, 1
			if !symbolic {
				args = append(args, "--var-file", "sample.inputs")
				origin, wantExit, count = "assignment", 1, 2
			}
			tr := readTrace(t, wantExit, args...)
			if tr.Query != nil || tr.find(t, "var.queues", 0).Origin != origin {
				t.Fatal("incorrect input origin")
			}
			if !slices.Contains(tr.find(t, "local.queues", 0).Dependencies, "var.queues") {
				t.Fatal("missing projection edge")
			}
			for i := 1; i <= count; i++ {
				key := tr.find(t, resource+"each.key", i)
				value := tr.find(t, resource+"each.value", i)
				delay := tr.find(t, resource+"delay_seconds", i)
				if key.Kind != "binding" || value.Kind != "binding" || delay.Kind != "assignment" || key.Type != "string" || delay.Type != "number" {
					t.Fatal("incorrect binding or assignment")
				}
				for _, n := range []analysis.Node{key, value, delay} {
					if n.Virtual != symbolic || n.Known == symbolic {
						t.Fatalf("incorrect iteration metadata for %s", n.Address)
					}
				}
			}
			if (tr.Report.Errors > 0) == symbolic {
				t.Fatal("unexpected queue validation result")
			}
		})
	}
}

func TestDebugNullability(t *testing.T) {
	const root = "../../examples/nulls"
	for _, tc := range []struct {
		mode, origin string
		exit         int
	}{
		{"symbolic", "symbolic_input", 0}, {"concrete", "default", 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			tr := readTrace(t, tc.exit, "debug", root, "--mode", tc.mode)
			settings := tr.find(t, "var.settings", 0)
			if settings.Origin != tc.origin || settings.Kind != "declaration" || settings.Nullability != "non_null" {
				t.Fatal("incorrect variable contract")
			}
			if tr.find(t, "local.delay", 0).Nullability != "non_null" {
				t.Fatal("lost optional default through try")
			}
			if tc.mode == "symbolic" && tr.find(t, "local.label", 0).Type != "string" {
				t.Fatal("lost common type of try alternatives")
			}
			if tc.mode == "concrete" {
				if tr.find(t, "var.labels", 0).Origin != "missing" || tr.find(t, "local.owner", 0).Nullability != "null" {
					t.Fatal("missing input or optional field")
				}
			}
		})
	}
	inputs := filepath.Join(t.TempDir(), "example.inputs")
	if err := os.WriteFile(inputs, []byte("settings = null\nlabels = {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := readTrace(t, 0, "explain", "local.delay", "--root", root, "--var-file", inputs)
	if tr.Query == nil || tr.Query.Kind != "query" || tr.Query.Type != "number" || !tr.Query.Known || tr.find(t, "var.settings", 0).Origin != "default_on_null" {
		t.Fatal("incorrect default or query result")
	}
}
