package analysis

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclparse"
	"github.com/zclconf/go-cty/cty"
)

const rulesFile = ".tfck.hcl"

// ReadRules loads rule levels from the nearest .tfck.hcl in the root or a
// parent directory, up to the repository that contains the root. It returns
// severities by diagnostic code; "off" disables a rule.
func ReadRules(root string) (map[string]string, error) {
	dir, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for {
		src, err := os.ReadFile(filepath.Join(dir, rulesFile))
		if err == nil {
			return parseRules(src)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("cannot read " + rulesFile)
		}
		parent := filepath.Dir(dir)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil || parent == dir {
			return nil, nil
		}
		dir = parent
	}
}

func parseRules(src []byte) (map[string]string, error) {
	fail := func(ds hcl.Diagnostics) error {
		line := 1
		if ds[0].Subject != nil {
			line = ds[0].Subject.Start.Line
		}
		return fmt.Errorf("%s:%d: %s", rulesFile, line, ds[0].Summary)
	}
	f, ds := hclparse.NewParser().ParseHCL(src, rulesFile)
	if ds.HasErrors() {
		return nil, fail(ds)
	}
	body, ds := f.Body.Content(&hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "rules"}}})
	if ds.HasErrors() {
		return nil, fail(ds)
	}
	levels := map[string]string{}
	for _, b := range body.Blocks {
		attrs, ds := b.Body.JustAttributes()
		if ds.HasErrors() {
			return nil, fail(ds)
		}
		for _, code := range sorted(attrs) {
			a := attrs[code]
			at := fmt.Sprintf("%s:%d: ", rulesFile, a.Range.Start.Line)
			if !knownIgnoreCode(code) || code == "TFCK_EVAL" {
				return nil, errors.New(at + "unknown rule " + code)
			}
			if levels[code] != "" {
				return nil, errors.New(at + "duplicate rule " + code)
			}
			v, ds := a.Expr.Value(nil)
			level := ""
			if !ds.HasErrors() && v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
				level = map[string]string{"off": "off", "warn": "warning", "error": "error"}[v.AsString()]
			}
			if level == "" {
				return nil, errors.New(at + code + ` must be "off", "warn" or "error"`)
			}
			levels[code] = level
		}
	}
	return levels, nil
}

// applyRules runs after inline suppressions and keeps diagnostic IDs. A level
// does not turn a check that was not performed into a warning or an error.
func (s *session) applyRules() {
	kept := s.report.Diagnostics[:0]
	for _, d := range s.report.Diagnostics {
		severity, hidden := applyLevel(d.Severity, s.Rules[d.Code], d.SyntaxError)
		switch {
		case hidden && d.Severity == "deferred":
			s.report.Deferred--
		case d.Severity == "error" && (hidden || severity != "error"):
			s.report.Errors--
		case d.Severity != "error" && severity == "error":
			s.report.Errors++
		}
		if hidden {
			s.report.Suppressed = append(s.report.Suppressed, d.ID)
			continue
		}
		d.Severity = severity
		kept = append(kept, d)
	}
	s.report.Diagnostics = kept
}
