package crosscheck

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/analysis"
	"github.com/mkusaka/tfck/internal/lsp"
)

type diffTFDiagnostic struct {
	Severity, Summary, Detail string
	Range                     *struct {
		Filename   string
		Start, End struct{ Line, Column, Byte int }
	}
}

type diffPlan struct {
	ok      bool
	diags   []diffTFDiagnostic
	Outputs map[string]struct {
		Value     json.RawMessage
		Sensitive bool
	}
}

type diffOracle struct {
	t                *testing.T
	bin, tmp, config string
}

func diffNewOracle(t *testing.T) diffOracle {
	bin := os.Getenv("TFCK_TERRAFORM")
	if bin == "" {
		t.Skip("set TFCK_TERRAFORM to a Terraform executable")
	}
	bin, err := exec.LookPath(bin)
	if err != nil {
		t.Fatal(err)
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	config := filepath.Join(tmp, "cli.tfrc")
	mirror := filepath.Join(tmp, "empty")
	if err := os.Mkdir(mirror, 0700); err != nil {
		t.Fatal(err)
	}
	// A missing dependency fails locally. There is no direct-install method.
	if err := os.WriteFile(config, []byte(fmt.Sprintf("provider_installation {\n filesystem_mirror { path = %q }\n}\n", mirror)), 0600); err != nil {
		t.Fatal(err)
	}
	o := diffOracle{t, bin, tmp, config}
	var version struct {
		Version string `json:"terraform_version"`
	}
	b, ok := o.exec(tmp, "version", "-json")
	if !ok || json.Unmarshal(b, &version) != nil || version.Version == "" {
		t.Fatal("TFCK_TERRAFORM is no Terraform")
	}
	t.Log("Terraform", version.Version)
	return o
}

func (o diffOracle) exec(dir string, args ...string) ([]byte, bool) {
	o.t.Helper()
	ctx, cancel := context.WithTimeout(o.t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, o.bin, args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + o.tmp, "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1", "TF_INPUT=0", "TF_CLI_CONFIG_FILE=" + o.config, "GOMAXPROCS=2", "PATH=" + os.Getenv("PATH")}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	var exit *exec.ExitError
	if ctx.Err() != nil || err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		o.t.Fatalf("terraform %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return b, err == nil
}

func (o diffOracle) load(files diffFiles) string {
	o.t.Helper()
	dir, err := os.MkdirTemp(o.tmp, "module-")
	if err != nil {
		o.t.Fatal(err)
	}
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			o.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			o.t.Fatal(err)
		}
	}
	return dir
}

func (o diffOracle) stream(dir string, args ...string) ([]diffTFDiagnostic, bool) {
	o.t.Helper()
	b, ok := o.exec(dir, args...)
	var out []diffTFDiagnostic
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(make([]byte, 4096), 4<<20)
	for s.Scan() {
		var event struct{ Diagnostic *diffTFDiagnostic }
		if err := json.Unmarshal(s.Bytes(), &event); err != nil {
			o.t.Fatalf("terraform %s emitted non-JSON: %s", args[0], s.Text())
		}
		if event.Diagnostic != nil {
			out = append(out, *event.Diagnostic)
		}
	}
	if err := s.Err(); err != nil {
		o.t.Fatal(err)
	}
	if !ok && len(out) == 0 {
		o.t.Fatalf("terraform %s failed without diagnostics: %s", args[0], b)
	}
	return out, ok
}

func (o diffOracle) plan(dir string, files diffFiles, testFiles, values bool) diffPlan {
	var p diffPlan
	for _, source := range files {
		if strings.Contains(source, `source = "./`) {
			// All module sources come from the generator and stay in this root.
			if ds, ok := o.stream(dir, "init", "-json", "-backend=false", "-input=false", "-no-color"); !ok {
				p.diags = ds
				return p
			}
			break
		}
	}
	if testFiles {
		p.diags, p.ok = o.stream(dir, "test", "-json", "-no-color", "-parallelism=1")
		return p
	}
	b, valid := o.exec(dir, "validate", "-json", "-no-color")
	var validation struct{ Diagnostics []diffTFDiagnostic }
	if err := json.Unmarshal(b, &validation); err != nil {
		o.t.Fatalf("terraform validate: %v: %s", err, b)
	}
	p.diags = validation.Diagnostics
	if !valid {
		return p
	}
	ds, ok := o.stream(dir, "plan", "-refresh=false", "-input=false", "-parallelism=1", "-lock=false", "-json", "-out=plan.bin")
	p.diags = append(p.diags, ds...)
	p.ok = ok
	if ok && values {
		b, ok := o.exec(dir, "show", "-json", "plan.bin")
		var plan struct {
			Planned json.RawMessage `json:"planned_values"`
		}
		if !ok || json.Unmarshal(b, &plan) != nil || json.Unmarshal(plan.Planned, &p) != nil {
			o.t.Fatalf("terraform show did not return planned values: %s", b)
		}
	}
	return p
}

type diffIssue struct {
	key, file, message string
	miss               bool
}

func diffAt(d diffTFDiagnostic, r analysis.Location) bool {
	if d.Range == nil || filepath.ToSlash(d.Range.Filename) != r.File {
		return false
	}
	start, end := d.Range.Start, d.Range.End
	return (start.Line < r.EndLine || start.Line == r.EndLine && start.Column <= r.EndColumn) &&
		(end.Line > r.Line || end.Line == r.Line && end.Column >= r.Column)
}

// diffSameBlock accepts a diagnostic elsewhere in the same top-level block:
// Terraform often points at an argument, and tfck at its value.
func diffSameBlock(files diffFiles, td diffTFDiagnostic, r analysis.Location) bool {
	if td.Range == nil || filepath.ToSlash(td.Range.Filename) != r.File {
		return false
	}
	for _, b := range diffBlocks(files[r.File], r.File) {
		s := b.Range()
		in := func(line int) bool { return s.Start.Line <= line && line <= b.Body.EndRange.End.Line }
		if in(td.Range.Start.Line) && in(r.Line) {
			return true
		}
	}
	return diffAt(td, r)
}

func diffFindings(r analysis.Report, p diffPlan, files diffFiles) []diffIssue {
	var issues []diffIssue
	for _, d := range r.Diagnostics {
		// Terraform stops at the first phase with an error, so only a plan
		// that succeeds refutes a finding.
		if d.Severity == "error" && d.Certainty != "possible" && d.Code != "TFCK_EVAL" && p.ok {
			issues = append(issues, diffIssue{"error/" + d.Code + "/" + d.Message, d.Range.File, fmt.Sprintf("tfck: %s (%s:%d); Terraform: accepted", d.Message, d.Range.File, d.Range.Line), false})
		}
	}
	// One finding accounts for one error of Terraform: first the findings at
	// the same place, then others in the same block.
	claimed := map[int]bool{}
	claim := func(near func(analysis.Location) bool) bool {
		for i, d := range r.Diagnostics {
			if !claimed[i] && (d.Severity == "error" || d.Severity == "warning") && (near(d.Range) || slices.ContainsFunc(d.Related, near)) {
				claimed[i] = true
				return true
			}
		}
		return false
	}
	var elsewhere []diffTFDiagnostic
	seen := map[string]bool{}
	for _, td := range p.diags {
		if td.Severity != "error" || td.Range == nil {
			continue
		}
		key := fmt.Sprint(td.Summary, *td.Range)
		if !seen[key] && !claim(func(r analysis.Location) bool { return diffAt(td, r) }) {
			elsewhere = append(elsewhere, td)
		}
		seen[key] = true
	}
	for _, td := range p.diags {
		if td.Severity == "error" && td.Range == nil { // Such as a cycle.
			if !slices.ContainsFunc(r.Diagnostics, func(d analysis.Diagnostic) bool { return d.Severity == "error" }) {
				summary, _, _ := strings.Cut(td.Summary, ":")
				issues = append(issues, diffIssue{"miss/" + summary, slices.Min(slices.Collect(maps.Keys(files))), "Terraform: " + td.Summary + "; tfck: no error", true})
			}
		}
	}
	for _, td := range elsewhere {
		if !claim(func(r analysis.Location) bool { return diffSameBlock(files, td, r) }) {
			issues = append(issues, diffIssue{"miss/" + td.Summary, td.Range.Filename, "Terraform: " + td.Summary + "; tfck: no error or warning of its own", true})
		}
	}
	return issues
}

func diffBlocks(source, file string) hclsyntax.Blocks {
	f, ds := hclsyntax.ParseConfig([]byte(source), file, hcl.InitialPos)
	if ds.HasErrors() {
		return nil
	}
	return f.Body.(*hclsyntax.Body).Blocks
}

func diffText(f diffFiles, e hcl.Range) string { return string(e.SliceBytes([]byte(f[e.Filename]))) }

func (o diffOracle) analyze(opt analysis.Options) analysis.Report {
	o.t.Helper()
	r, err := analysis.Analyze(o.t.Context(), opt)
	if err != nil {
		o.t.Fatal(err)
	}
	return r
}

func diffQuote(s string) string {
	return strconv.Quote(strings.NewReplacer("${", "$${", "%{", "%%{").Replace(s))
}

func (o diffOracle) values(opt analysis.Options, files diffFiles, report analysis.Report, p diffPlan) []diffIssue {
	var checks []struct{ file, name, expr, want string }
	known := map[string]analysis.Node{}
	for _, n := range report.Nodes {
		known[n.Address] = n
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if filepath.Dir(file) != "." || !strings.HasSuffix(file, ".tf") {
			continue
		}
		for _, b := range diffBlocks(files[file], file) {
			if b.Type != "output" || len(b.Labels) != 1 {
				continue
			}
			a := b.Body.Attributes["value"]
			if a == nil {
				continue
			}
			name := b.Labels[0]
			n, ok := known["output."+name]
			v, planned := p.Outputs[name]
			if !ok || !n.Known || n.Sensitive || v.Sensitive {
				continue
			}
			// Null outputs are omitted from planned_values; unknown outputs have no value.
			if planned && len(v.Value) == 0 {
				continue
			}
			want := "null"
			if planned {
				want = string(v.Value)
			}
			checks = append(checks, struct{ file, name, expr, want string }{file, name, diffText(files, a.Expr.Range()), want})
		}
	}
	var issues []diffIssue
	// One query handles all outputs. A null/unknown reply needs per-output probes.
	var equals []string
	for _, c := range checks {
		equals = append(equals, "(jsondecode(jsonencode(("+c.expr+"))) == jsondecode("+diffQuote(c.want)+"))")
	}
	if len(checks) > 0 {
		opt.Query = "alltrue([" + strings.Join(equals, ",") + "]) ? 1 : null"
		if n := o.analyze(opt).Answer; n != nil && n.Known && n.Nullability == "null" {
			for i, c := range checks {
				opt.Query = equals[i] + " ? 1 : null"
				if n := o.analyze(opt).Answer; n != nil && n.Known && n.Nullability == "null" {
					issues = append(issues, diffIssue{"value", c.file, fmt.Sprintf("Terraform output %s = %s; tfck query returned a different known value", c.name, c.want), false})
				}
			}
		}
	}
	if len(checks) == 0 {
		return issues
	}
	ws := lsp.OpenWorkspace(o.t.Context(), opt.Root, []string{opt.Root}, []string{opt.Root}, func(string) bool { return true })
	symbols, err := ws.Select(lsp.Query{All: true}, true)
	if err != nil {
		o.t.Fatal(err)
	}
	for _, hit := range symbols.Hits {
		for _, s := range hit.Symbols {
			if s.Kind != "output" {
				continue
			}
			c := slices.IndexFunc(checks, func(c struct{ file, name, expr, want string }) bool { return c.name == s.Name })
			if c < 0 || s.Value == checks[c].expr {
				continue
			} // The symbol API returns source when it cannot render a primitive.
			var want any
			decoder := json.NewDecoder(strings.NewReader(checks[c].want))
			decoder.UseNumber()
			if decoder.Decode(&want) != nil {
				continue
			}
			switch want.(type) {
			case string, json.Number, bool:
				if fmt.Sprint(want) != s.Value {
					issues = append(issues, diffIssue{"symbol", s.File, fmt.Sprintf("Terraform output = %q; tfck symbol = %q", want, s.Value), false})
				}
			}
		}
	}
	return issues
}

// Advice is checked by Terraform itself on the same configuration and inputs.
// Only claims with a concrete, side-effect-free predicate are probed.
func diffPredicates(files diffFiles, ds []analysis.Diagnostic) (diffFiles, []diffIssue) {
	probes := diffFiles{}
	var checks []diffIssue
	for _, d := range ds {
		file := d.Range.File
		if filepath.Dir(file) != "." || !strings.HasSuffix(file, ".tf") {
			continue
		}
		src := files[file]
		var predicate string
		for _, block := range diffBlocks(src, file) {
			_ = hclsyntax.VisitAll(block, func(node hclsyntax.Node) hcl.Diagnostics {
				span := node.Range()
				same := func(r analysis.Location, s hcl.Range) bool {
					return r.Line == s.Start.Line && r.Column == s.Start.Column && r.EndLine == s.End.Line && r.EndColumn == s.End.Column
				}
				text := func(x hclsyntax.Expression) string { return "(" + diffText(files, x.Range()) + ")" }
				if predicate != "" {
					return nil
				}
				switch x := node.(type) {
				case *hclsyntax.FunctionCallExpr:
					a := x.Args
					if d.Code == "TFCK_CAN" && x.Name == "can" && same(d.Range, span) {
						predicate = text(x)
					}
					for i, arg := range a {
						if !same(d.Range, arg.Range()) {
							continue
						}
						switch {
						case d.Code == "TFCK_TRY" && x.Name == "try" && i > 0:
							predicate = "can(" + text(a[i-1]) + ")"
						case d.Code == "TFCK_LOOKUP" && x.Name == "lookup" && i == 2:
							predicate = "can(" + text(a[0]) + "[" + text(a[1]) + "])"
						case d.Code == "TFCK_COALESCE" && x.Name == "coalesce" && i == 1 && strings.HasPrefix(d.Message, "The first"):
							predicate = text(a[0]) + " != null && " + text(a[0]) + ` != ""`
						case d.Code == "TFCK_COALESCE" && x.Name == "coalesce" && i == 1:
							var empty []string
							for _, arg := range a[i:] {
								empty = append(empty, "("+text(arg)+" == null || "+text(arg)+` == "")`)
							}
							predicate = strings.Join(empty, " && ")
						case d.Code == "TFCK_COALESCELIST" && x.Name == "coalescelist" && strings.HasPrefix(d.Message, "An empty"):
							predicate = "length(" + text(arg) + ") == 0"
						case d.Code == "TFCK_COALESCELIST" && x.Name == "coalescelist" && i > 0:
							predicate = "length(" + text(a[i-1]) + ") > 0"
						}
					}
				case *hclsyntax.ConditionalExpr:
					if d.Code == "TFCK_NULL_BRANCH" {
						if same(d.Range, x.TrueResult.Range()) {
							predicate = "!" + text(x.Condition)
						}
						if same(d.Range, x.FalseResult.Range()) {
							predicate = text(x.Condition)
						}
					}
				case *hclsyntax.BinaryOpExpr:
					if d.Code == "TFCK_COMPARE" && same(d.Range, span) {
						predicate = text(x)
						if strings.HasSuffix(d.Message, " false") {
							predicate = "!" + predicate
						}
					}
				}
				return nil
			})
		}
		if predicate == "" {
			continue
		}
		// Only root var/local references can be copied out of expression scope.
		x, ds := hclsyntax.ParseExpression([]byte(predicate), file, hcl.InitialPos)
		if ds.HasErrors() || slices.ContainsFunc(x.Variables(), func(tr hcl.Traversal) bool { return tr.RootName() != "var" && tr.RootName() != "local" }) {
			continue
		}
		name := fmt.Sprintf("diff_probe_%d", len(checks))
		probes[name+".tf"] = fmt.Sprintf("output %q { value = try(nonsensitive(sensitive(%s)), null) }\n", name, predicate)
		checks = append(checks, diffIssue{"advice/" + d.Code + "/" + d.Message, file, fmt.Sprintf("tfck: %s; Terraform: %s is false", d.Message, predicate), false})
	}
	return probes, checks
}

func (o diffOracle) observe(files diffFiles, testFiles bool) ([]diffIssue, bool) {
	dir := o.load(files)
	defer os.RemoveAll(dir)
	p := o.plan(dir, files, testFiles, !testFiles)
	opt := analysis.Options{Root: dir, Concrete: !testFiles, Cases: testFiles, Trace: !testFiles, IgnoreEnvironment: true}
	report := o.analyze(opt)
	issues := diffFindings(report, p, files)
	if testFiles {
		return issues, true
	}
	if !p.ok {
		return issues, false
	}
	issues = append(issues, o.values(opt, files, report, p)...)
	symbolic := opt
	symbolic.Concrete, symbolic.Trace = false, false
	sr := o.analyze(symbolic)
	probes, checks := diffPredicates(files, sr.Diagnostics)
	if len(checks) > 0 {
		ps := maps.Clone(files)
		maps.Copy(ps, probes)
		trial := o.load(ps)
		q := o.plan(trial, ps, false, true)
		os.RemoveAll(trial)
		for i, c := range checks {
			if v := q.Outputs[fmt.Sprintf("diff_probe_%d", i)]; string(v.Value) == "false" {
				issues = append(issues, c)
			}
		}
	}
	issues = append(issues, o.unusedKeys(files, sr.Diagnostics, p)...)
	return append(issues, o.nullReach(files, sr.Diagnostics)...), true
}

// Removing a discarded literal key must leave the planned outputs unchanged.
// Do not remove expressions whose eager evaluation can fail or carry marks.
func (o diffOracle) unusedKeys(files diffFiles, ds []analysis.Diagnostic, prior diffPlan) []diffIssue {
	var issues []diffIssue
	for _, d := range ds {
		if d.Code != "TFCK_EXTRA" && d.Code != "TFCK_DUPLICATE_KEY" {
			continue
		}
		file := d.Range.File
		src := files[file]
		for _, b := range diffBlocks(src, file) {
			_ = hclsyntax.VisitAll(b, func(n hclsyntax.Node) hcl.Diagnostics {
				x, ok := n.(*hclsyntax.ObjectConsExpr)
				if !ok {
					return nil
				}
				for i, item := range x.Items {
					r := item.KeyExpr.Range()
					if r.Start.Line != d.Range.Line || r.Start.Column != d.Range.Column {
						continue
					}
					if d.Code == "TFCK_DUPLICATE_KEY" {
						key, kd := item.KeyExpr.Value(nil)
						if kd.HasErrors() {
							continue
						}
						j := slices.IndexFunc(x.Items[:i], func(it hclsyntax.ObjectConsItem) bool {
							k, diag := it.KeyExpr.Value(nil)
							return !diag.HasErrors() && k.RawEquals(key)
						})
						if j < 0 {
							continue
						}
						i, item = j, x.Items[j]
					}
					v, vd := item.ValueExpr.Value(nil)
					if vd.HasErrors() || !v.IsWhollyKnown() || v.ContainsMarked() {
						continue
					}
					start, end := item.KeyExpr.Range().Start.Byte, item.ValueExpr.Range().End.Byte
					if i+1 < len(x.Items) {
						end = x.Items[i+1].KeyExpr.Range().Start.Byte
					} else if i > 0 {
						start = x.Items[i-1].ValueExpr.Range().End.Byte
					}
					ps := maps.Clone(files)
					ps[file] = src[:start] + src[end:]
					if d := diffBlocks(ps[file], file); d == nil {
						continue
					}
					trial := o.load(ps)
					p := o.plan(trial, ps, false, true)
					os.RemoveAll(trial)
					if p.ok && !reflect.DeepEqual(prior.Outputs, p.Outputs) {
						issues = append(issues, diffIssue{"advice/" + d.Code, file, "tfck claims the key is discarded; removing it changes Terraform's planned outputs", false})
					}
				}
				return nil
			})
		}
	}
	return issues
}

func (o diffOracle) nullReach(files diffFiles, ds []analysis.Diagnostic) []diffIssue {
	var warnings []analysis.Diagnostic
	for _, d := range ds {
		if d.Code == "TFCK_NULL_USE" && len(d.Related) == 1 {
			warnings = append(warnings, d)
		}
	}
	if len(warnings) == 0 {
		return nil
	}
	// Exhaust only closed, single-boolean input domains, not arbitrary defaults.
	name, flip := "", ""
	for file, src := range files {
		if !strings.HasSuffix(file, ".tf") || strings.HasSuffix(file, "_override.tf") || filepath.Base(file) == "override.tf" {
			return nil
		}
		if filepath.Dir(file) != "." {
			continue
		}
		for _, b := range diffBlocks(src, file) {
			if b.Type != "variable" {
				continue
			}
			a := b.Body.Attributes
			if name != "" || a["type"] == nil || a["nullable"] == nil || a["default"] == nil || diffText(files, a["type"].Expr.Range()) != "bool" || diffText(files, a["nullable"].Expr.Range()) != "false" {
				return nil
			}
			switch diffText(files, a["default"].Expr.Range()) {
			case "true":
				flip = "false"
			case "false":
				flip = "true"
			default:
				return nil
			}
			name = b.Labels[0]
		}
	}
	if name == "" {
		return nil
	}
	vs := maps.Clone(files)
	vs["terraform.tfvars"] = name + " = " + flip + "\n"
	dir := o.load(vs)
	defer os.RemoveAll(dir)
	if p := o.plan(dir, vs, false, false); !p.ok {
		return nil
	}
	var issues []diffIssue
	for _, d := range warnings {
		issues = append(issues, diffIssue{"advice/TFCK_NULL_USE", d.Range.File, "tfck reports reachable null use; Terraform plans for both false and true", false})
	}
	return issues
}
