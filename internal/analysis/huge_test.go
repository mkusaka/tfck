package analysis

import (
	"testing"
	"time"
)

// A number such as 1e9999999 must not be written out.
func TestHugeNumbers(t *testing.T) {
	start := time.Now()
	for name, src := range map[string]string{
		"default":  "variable \"v\" {\n  type    = string\n  default = 1e9999999\n}\n",
		"list":     "variable \"v\" {\n  type    = list(string)\n  default = [1e9999999, -1e9999999]\n}\n",
		"small":    "variable \"v\" {\n  type    = string\n  default = 1e-9999999\n}\n",
		"function": "output \"v\" {\n  value = [tostring(1e9999999), jsonencode(1e9999999), join(\",\", [1e9999999])]\n}\n",
		"template": "output \"v\" {\n  value = \"a${1e9999999}\"\n}\n",
		"index":    "output \"v\" {\n  value = { a = 1 }[1e9999999]\n}\n",
		"key":      "locals {\n  n = 1e9999999\n}\noutput \"v\" {\n  value = [[1, 2][(1e9999999)], { a = 1 }[(1e9999999)], local.n, -local.n, local.n == 1e9999999]\n}\n",
		"argument": "resource \"terraform_data\" \"v\" {\n  count            = 1e9999999\n  triggers_replace = { a = 1e9999999 }\n}\n",
	} {
		for _, d := range check(t, Options{Root: t.TempDir(), Cases: true, Files: map[string][]byte{"main.tf": []byte(src)}}).Diagnostics {
			if d.Severity == "error" && name != "index" {
				t.Errorf("%s: %s", name, d.Message)
			}
		}
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}
