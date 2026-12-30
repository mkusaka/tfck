"""Compare tfck with Terraform console and validate on provider-free fixtures."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
TERRAFORM = shutil.which(os.getenv("TFCK_TERRAFORM", "terraform"))
if not TERRAFORM:
    raise SystemExit("Install Terraform or set TFCK_TERRAFORM")
TERRAFORM = Path(TERRAFORM).resolve()
SOURCE = """
variable "a" {
  type = number
  default = 7
  nullable = false
}
variable "b" {
  type = number
  default = 7
}
variable "options" {
  type = object({ x = optional(number, 9), y = optional(number) })
  nullable = false
  default = {}
}
locals {
  required = var.a
  nullable = var.b
  filled   = var.options.x
  empty    = var.options.y
  kept     = try(var.b, 8)
  missing  = try(var.options.y, 10)
  caught   = try(tonumber("invalid"), 17)
}
"""
FIELDS = ["required", "nullable", "filled", "empty", "kept", "missing", "caught"]
CASES = [
    ("", [7, 7, 9, None, 7, None, 17]),
    ("a=null\nb=null\noptions={x=null,y=null}", [7, None, 9, None, None, None, 17]),
    ("a=3\nb=4\noptions={x=5,y=6}", [3, 4, 5, 6, 4, 6, 17]),
]


def main(folder):
    if len(sys.argv) == 2:
        binary = Path(sys.argv[1]).resolve()
    else:
        binary = folder / "tfck"
        subprocess.run(["go", "build", "-o", binary, "./cmd/tfck"], cwd=ROOT, check=True)
    config = folder / "main.tf"
    inputs = folder / "case.inputs"
    env = {"PATH": os.environ["PATH"], "HOME": str(folder), "CHECKPOINT_DISABLE": "1"}

    def terraform(*args, expression=""):
        return subprocess.run(
            [TERRAFORM, *args], cwd=folder, input=expression, text=True,
            capture_output=True, timeout=20, env=env,
        )

    def analyze():
        result = subprocess.run(
            [binary, "debug", "--offline", "--var-file", inputs],
            cwd=folder, capture_output=True, timeout=20, env=env,
        )
        assert result.returncode in (0, 1)
        payload = json.loads(result.stdout)
        return payload, {d["code"] for d in payload["report"]["diagnostics"]}

    expression = "jsonencode([" + ",".join("local." + k for k in FIELDS) + "])\n"
    for index, (variables, expected) in enumerate(CASES):
        inputs.write_text(variables + "\n", encoding="utf-8")
        config.write_text(SOURCE, encoding="utf-8")
        result = terraform("console", "-no-color", "-var-file=case.inputs", expression=expression)
        assert result.returncode == 0, "Terraform console failed"
        observed = json.loads(json.loads(result.stdout))
        assert observed == expected, observed
        # Compare exact values without teaching the tfck debug protocol to reveal them.
        checks = " && ".join(
            f"local.{name} == {json.dumps(value)}" for name, value in zip(FIELDS, observed)
        )
        config.write_text(SOURCE + '\ncheck "equivalent" {\n assert {\n condition = ' +
                          checks + '\n error_message = "Mismatch"\n }\n}\n', encoding="utf-8")
        payload, codes = analyze()
        assert not payload["report"]["errors"] and "TFCK_CONDITION" not in codes, codes
        assert {"TFCK_DEFAULT_NON_NULL", "TFCK_TRY"} <= codes, codes
        if index == 1:
            assert {"TFCK_NULL_DEFAULT", "TFCK_OVERRIDE_DEFAULT"} <= codes, codes
        if index == 0:
            # Ensure a deliberately unequal observation would fail this comparison.
            config.write_text(config.read_text().replace("local.required == 7", "local.required == 8"))
            _, mismatched = analyze()
            assert "TFCK_CONDITION" in mismatched
        nodes = {n["address"]: n for n in payload["nodes"]}
        for field, value in zip(FIELDS, observed):
            node = nodes["local." + field]
            assert node["known"]
            assert node["nullability"] == ("null" if value is None else "non_null")
    config.write_text('variable "a" {\n type = number\n nullable = false\n default = null\n}\n')
    inputs.write_text("")
    assert terraform("validate", "-json").returncode == 1
    payload, codes = analyze()
    assert payload["report"]["errors"] and "TFCK_NULL" in codes, codes
    for expansion in ("count = 0", "for_each = {}"):
        config.write_text('resource "terraform_data" "demo" {\n  ' + expansion +
                          '\n  input = try(var.missing, "ok")\n}\n')
        oracle = terraform("validate", "-json")
        assert oracle.returncode == 1
        assert any("undeclared input variable" in d["summary"]
                   for d in json.loads(oracle.stdout)["diagnostics"])
        payload, codes = analyze()
        assert payload["report"]["errors"] == 1 and "TFCK_REFERENCE" in codes
    print("Terraform differential passed for defaults and empty expansions")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        main(Path(temp))
