package analysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mkusaka/tfck/internal/provider"
)

func TestValuesArguments(t *testing.T) {
	reg, err := provider.Load("../provider/testdata/aws-schema.json", "../provider/testdata/aws-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	opt := snapshot(t, `
module "m" { source = "./child" }
module "gone" { source = "./nowhere" }
resource "aws_sqs_queue" "q" {}
data "aws_ami" "a" {}
ephemeral "aws_ssm_parameter" "e" {}
locals { l = 1 }
`)
	opt.Provider = reg
	opt.Files["child/main.tf"] = []byte("variable \"req\" { type = string }\nvariable \"opt\" { default = 1 }\nlocals { z = 1 }")
	const meta = "count for_each provider depends_on lifecycle{}"
	for _, tc := range []struct {
		kind   string
		labels []string
		path   []string
		want   string
	}{
		{"resource", nil, nil, "aws_sqs_queue terraform_data"},
		{"data", nil, nil, "terraform_remote_state"},
		{"variable", nil, nil, ""},
		{"module", []string{"m"}, nil, "source* version providers count for_each depends_on opt:any req*:string"},
		{"module", []string{"gone"}, nil, "source* version providers count for_each depends_on"},
		{"resource", []string{"aws_sqs_queue", "q"}, nil, meta + " connection{} provisioner{} delay_seconds:number name:string name_prefix:string tags:map(string)"},
		{"resource", []string{"aws_sqs_queue", "q"}, []string{"timeouts"}, ""},
		{"data", []string{"aws_ami", "a"}, nil, meta},
		{"ephemeral", []string{"aws_ssm_parameter", "e"}, nil, meta},
		{"local", []string{"l"}, nil, ""},
		{"resource", []string{"aws_sqs_queue", "none"}, nil, ""},
		{"data", []string{"aws_sqs_queue", "q"}, nil, ""},
	} {
		got := []string{}
		for _, f := range Arguments(t.Context(), opt, tc.kind, tc.labels, tc.path) {
			s := f.Name
			if f.Required {
				s += "*"
			}
			if f.Block {
				s += "{}"
			}
			if f.Type != "" {
				s += ":" + f.Type
			}
			got = append(got, s)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s %v %v = %q, want %q", tc.kind, tc.labels, tc.path, strings.Join(got, " "), tc.want)
		}
	}
	opt.Provider = nil
	if got := Arguments(t.Context(), opt, "resource", nil, nil); got != nil {
		t.Errorf("without schema: %v", got)
	}
}

// An escaping block holds provider arguments, once each.
func TestValuesEscapingBlocks(t *testing.T) {
	for body, want := range map[string]int{
		"_ {\n input = 1\n }":                       0,
		"_ {\n count = 1\n }":                       0,
		"count = 1\n _ {\n count = 1\n }":           0,
		"_ {}\n _ {}":                               1,
		"input = 1\n _ {\n input = 2\n }":           1,
		"_ {\n input = 1\n }\n _ {\n input = 2\n }": 1,
		"_ {\n input = local.missing\n }":           0,
	} {
		got := valuesCodes(check(t, snapshot(t, fmt.Sprintf("resource \"terraform_data\" \"x\" {\n %s\n}\n", body))))
		if n := len(slices.DeleteFunc(slices.Clone(got), func(c string) bool { return c != "TFCK_DUPLICATE" })); n != want {
			t.Errorf("%q: %v", body, got)
		}
		if strings.Contains(body, "missing") && !slices.Contains(got, "TFCK_REFERENCE") {
			t.Errorf("%q is not checked: %v", body, got)
		}
	}
}
