package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const casesModule = `variable "create" {
  type    = bool
  default = true
}
variable "env" {
  type = string
  validation {
    condition     = contains(["dev", "stg", "prod"], var.env)
    error_message = "Choose an environment."
  }
}
variable "names" {
  type    = list(string)
  default = []
}
variable "secret" {
  type      = bool
  sensitive = true
}
locals {
  alias = var.env
  size  = { dev = 1, prod = 2 }
}
resource "terraform_data" "a" { count = var.create ? 1 : 0 }
resource "terraform_data" "b" {
  count = var.create ? 1 : 0
  input = terraform_data.a[0].id
}
resource "terraform_data" "c" {
  for_each = { for n in var.names : n => n if var.create }
  input    = terraform_data.a[0].id
}
module "m" {
  source = "./m"
  env    = var.env
}
`

func itoa(n int) string { return strconv.Itoa(n) }

func TestCases(t *testing.T) {
	const child = `variable "env" { type = string }
locals { ports = { dev = 1, stg = 2 } }
output "port" { value = local.ports[var.env] }
`
	for _, tc := range []struct {
		name, source, profile string
		files                 map[string]string
		want                  []string
	}{
		{"valid", `output "x" { value = one(terraform_data.a[*].id) }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\""}},
		{"disabled resource", `output "x" { value = terraform_data.a[0].id }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\"", "main.tf:37 Invalid index, when var.create is false"}},
		{"through a local", `output "x" { value = local.size[local.alias] }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\"", "main.tf:37 Invalid index, when var.env is \"stg\""}},
		{"already reported", `output "x" { value = local.size[var.env] }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\"", "main.tf:37 The validation of var.env permits a value that has no entry in this collection"}},
		{"omitted inputs", `output "x" { value = var.names[0] }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\"", "main.tf:37 Invalid index, when every input with a default is omitted"}},
		{"untyped boolean", "variable \"on\" { default = true }\nresource \"terraform_data\" \"d\" { count = var.on ? 1 : 0 }\n" + `output "x" { value = terraform_data.d[0].id }`, "", nil, []string{"m/main.tf:3 Invalid index, when var.env is \"prod\"", "main.tf:37 var.on has no type, so tfck and Terraform accept any value", "main.tf:39 Invalid index, when var.on is false"}},
		{"variable files", `output "x" { value = var.names[0] }`, "", map[string]string{
			"prod.tfvars": "env = \"prod\"\nnames = [\"a\"]\n", "dev.tfvars": "env = \"dev\"\n", "odd.tfvars.json": `{"env":"qa","names":["a"]}`, "broken.tfvars": "env = ",
			"envs/eu/dev.tfvars": "env = \"dev\"\n", "other/main.tf": "", "other/x.tfvars": "env = \"dev\"\n",
		}, []string{
			"m/main.tf:3 Invalid index, when var.env is \"prod\", or when using odd.tfvars.json, or when using prod.tfvars",
			"main.tf:8 Failed validation, when using odd.tfvars.json",
			"main.tf:37 Invalid index, when using dev.tfvars, or when using envs/eu/dev.tfvars",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := snapshot(t, casesModule+tc.source+"\n")
			opt.Files["m/main.tf"] = []byte(child)
			opt.Cases = true
			for name, text := range tc.files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(opt.Root, name)), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(opt.Root, name), []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var got []string
			r := check(t, opt)
			for _, d := range r.Diagnostics {
				if d.Severity == "warning" {
					got = append(got, d.Range.File+":"+strings.TrimSpace(strings.Join([]string{itoa(d.Range.Line), d.Message}, " ")))
				}
			}
			broken := 0
			if tc.files["broken.tfvars"] != "" {
				broken = 1
			}
			if r.Errors != broken || !slices.Equal(got, tc.want) {
				t.Fatalf("got %q\nwant %q", got, tc.want)
			}
		})
	}
	opt := snapshot(t, casesModule+`output "x" { value = var.names[0] }`)
	opt.Files["m/main.tf"], opt.Cases, opt.Strict = []byte(child), true, true
	if !slices.ContainsFunc(check(t, opt).Diagnostics, func(d Diagnostic) bool {
		return strings.HasSuffix(d.Message, "when every input with a default is omitted")
	}) {
		t.Fatal("strict does not check omitted inputs")
	}
}
