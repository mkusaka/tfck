package analysis

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSymbolicTerraformValidate(t *testing.T) {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("TFCK_TERRAFORM is not set")
	}
	const seed = 9203
	t.Logf("PCG seed=(%d, 0), modules=16", seed)
	rng := rand.New(rand.NewPCG(seed, 0))
	opt := snapshot(t, "")
	accepted := 0
	for i := range 16 {
		nullable := rng.IntN(2) == 0
		items := "local.alias"
		if nullable {
			items = "local.alias == null ? tomap({}) : local.alias"
		}
		group, filter := "v.label", `v.label != "skip"`
		if rng.IntN(2) == 0 {
			group, filter = `tonumber("not-a-number")`, "false"
		}
		result := "local.groups"
		if i%5 == 0 {
			result = "local.missing"
		}
		source := fmt.Sprintf(propertyInputs, nullable, items, group, filter, rng.IntN(3)) + fmt.Sprintf(`
resource "terraform_data" "item" {
  for_each = local.labels
  input = each.value
}
resource "terraform_data" "sample" {
  count = var.active ? length(var.rows) : %d
  input = merge(local.settings, { index = count.index, tags = var.tags })
}
output "result" { value = %s }
`, rng.IntN(3), result)
		if err := os.WriteFile(filepath.Join(opt.Root, "main.tf"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), bin, "validate", "-json", "-no-color")
		cmd.Dir = opt.Root
		cmd.Env = append(cmd.Environ(), "TF_IN_AUTOMATION=1", "TF_CLI_ARGS=", "TF_CLI_ARGS_validate=")
		out, err := cmd.Output()
		var validation struct {
			Valid *bool `json:"valid"`
		}
		if json.Unmarshal(out, &validation) != nil || validation.Valid == nil || (err == nil) != *validation.Valid || err != nil && cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("case %d: unexpected terraform validate result: %v", i, err)
		}
		if !*validation.Valid {
			if i%5 != 0 {
				t.Fatalf("case %d: Terraform rejected a valid-by-construction module\n%s", i, source)
			}
			continue
		}
		accepted++
		opt.Files["main.tf"] = []byte(source)
		opt.Strict = rng.IntN(2) == 0
		for _, d := range check(t, opt).Diagnostics {
			if d.Severity == "error" && d.Certainty == "definite" {
				t.Fatalf("case %d: Terraform accepted a module with definite %s at %v\n%s", i, d.Code, d.Range, source)
			}
		}
	}
	if accepted != 12 {
		t.Fatalf("Terraform accepted %d of 16 modules, want 12", accepted)
	}
	t.Logf("Terraform accepted %d modules; checked all for definite errors", accepted)
}
