package analysis

import (
	"bytes"
	"slices"
	"strings"
	"unicode"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
)

const ignoreMarker = "tfck:ignore"

type inlineIgnore struct {
	at                 hcl.Range
	codes              []string
	line               int
	matched, unchecked bool
}

func (s *session) readIgnores(name string, src []byte) {
	if strings.HasSuffix(name, ".json") || !bytes.Contains(src, []byte(ignoreMarker)) && len(s.ignores[name]) == 0 {
		return
	}
	if old, exists := s.sources[name]; exists {
		// Explicit input files can share a displayed basename. Do not apply
		// one file's comments to a different source with that name.
		if !bytes.Equal(old, src) {
			delete(s.ignores, name)
		}
		return
	}
	tokens, _ := hclsyntax.LexConfig(src, name, hcl.InitialPos)
	var ignores []inlineIgnore
	type codeLine struct{ line, last int }
	var lines []codeLine
	code := func(line, offset int) {
		if i := len(lines) - 1; i >= 0 && lines[i].line == line {
			lines[i].last = offset
		} else {
			lines = append(lines, codeLine{line, offset})
		}
	}
	for _, t := range tokens {
		switch t.Type {
		case hclsyntax.TokenComment:
			comment := strings.TrimRight(string(t.Bytes), "\r\n")
			body := comment[1:]
			switch {
			case strings.HasPrefix(comment, "//"):
				body = comment[2:]
			case strings.HasPrefix(comment, "/*"):
				if t.Range.Start.Line != t.Range.End.Line {
					continue
				}
				body = strings.TrimSuffix(comment[2:], "*/")
			}
			tail, ok := strings.CutPrefix(strings.TrimSpace(body), ignoreMarker)
			if !ok || tail != "" && strings.TrimLeftFunc(tail, unicode.IsSpace) == tail {
				continue
			}
			tail = strings.TrimSpace(tail)
			if i := strings.IndexFunc(tail, unicode.IsSpace); i >= 0 {
				tail = tail[:i]
			}
			r := t.Range
			r.End.Line, r.End.Byte = r.Start.Line, r.Start.Byte+len(comment)
			ignores = append(ignores, inlineIgnore{at: r, codes: strings.Split(tail, ","), line: len(src) + 2})
		case hclsyntax.TokenNewline, hclsyntax.TokenEOF:
		default:
			code(t.Range.Start.Line, t.Range.Start.Byte)
			if t.Range.End.Line > t.Range.Start.Line && t.Range.End.Column > 1 {
				code(t.Range.End.Line, t.Range.End.Byte-1)
			}
		}
	}
	kept := ignores[:0]
	for _, x := range ignores {
		line := x.at.Start.Line
		i, same := slices.BinarySearchFunc(lines, line, func(l codeLine, line int) int { return l.line - line })
		switch {
		case same && lines[i].last > x.at.Start.Byte:
			continue // A leading block comment on a code line is neither form.
		case i < len(lines):
			x.line = lines[i].line
		}
		kept = append(kept, x)
	}
	if len(kept) > 0 {
		if s.ignores == nil {
			s.ignores = map[string][]inlineIgnore{}
		}
		s.ignores[name] = kept
	}
}

func (s *session) incompleteIgnoreRange(r hcl.Range) {
	xs := s.ignores[r.Filename]
	i, _ := slices.BinarySearchFunc(xs, r.Start.Line, func(x inlineIgnore, line int) int { return x.line - line })
	for ; i < len(xs) && xs[i].line <= r.End.Line; i++ {
		xs[i].unchecked = true
	}
}

func (s *session) incompleteIgnoreBody(body hcl.Body) {
	if native, ok := body.(*hclsyntax.Body); ok && len(s.ignores) > 0 {
		s.incompleteIgnoreRange(native.SrcRange)
	}
}

// Keep the public code list independent of which checks happened to report.
func knownIgnoreCode(code string) bool {
	switch code {
	case "TFCK_APPLY_KEYS", "TFCK_CAN", "TFCK_CHECK_DATA", "TFCK_COALESCE", "TFCK_COALESCELIST", "TFCK_COERCE", "TFCK_CONDITION", "TFCK_CONNECTION",
		"TFCK_CONVERSION", "TFCK_COUNT", "TFCK_CYCLE", "TFCK_DEFAULT_NON_NULL", "TFCK_DUPLICATE", "TFCK_DUPLICATE_KEY",
		"TFCK_DYNAMIC", "TFCK_EACH", "TFCK_ENUM", "TFCK_EVAL", "TFCK_EXPRESSION", "TFCK_EXTRA", "TFCK_HIDDEN_ATTRIBUTE",
		"TFCK_FUNCTION", "TFCK_IGNORE", "TFCK_IMPORT", "TFCK_INPUT", "TFCK_INPUT_UNAVAILABLE", "TFCK_KEY", "TFCK_KEYS", "TFCK_LIMIT", "TFCK_LOOKUP",
		"TFCK_META", "TFCK_MODULE", "TFCK_MOVED", "TFCK_NAME", "TFCK_NULL", "TFCK_NULL_BRANCH", "TFCK_NULL_CONFLICT", "TFCK_NULL_DEFAULT",
		"TFCK_NULL_META", "TFCK_NULL_USE", "TFCK_NULL_VALIDATION", "TFCK_OPTIONAL_DEFAULT", "TFCK_OVERRIDE_DEFAULT",
		"TFCK_PROVIDER", "TFCK_PROVISIONER", "TFCK_RANGE", "TFCK_REFERENCE", "TFCK_REMOVED", "TFCK_REQUIRED", "TFCK_SCHEMA", "TFCK_SCOPE", "TFCK_UNUSED", "TFCK_BACKEND", "TFCK_LOCK", "TFCK_INTERFACE", "TFCK_UNMOVED", "TFCK_TEST", "TFCK_TRY", "TFCK_TYPE",
		"TFCK_ARGUMENT", "TFCK_BLOCK", "TFCK_COMPARE", "TFCK_DEFAULT_INVALID", "TFCK_KEY_COVERAGE", "TFCK_OPTIONAL_USE", "TFCK_VERSION", "TFCK_EPHEMERAL", "TFCK_LIFECYCLE_PATH", "TFCK_SENSITIVE",
		"TFCK-V001", "TFCK-V002", "TFCK-V003", "TFCK-V004", "TFCK-V005", "TFCK-V006", "TFCK-V007", "TFCK-V008",
		"TFCK-V009", "TFCK-V010", "TFCK-V011", "TFCK-V012", "TFCK-V013", "TFCK_VALUE", "TFCK_REPLACE", "TFCK_PROVIDER_DEFAULT", "TFCK_LEGACY", "TFCK_UNPINNED", "TFCK_UNTYPED":
		return true
	}
	return false
}

type providerCoverage struct{ schema, catalog, rpc bool }

func (s *session) noteIgnoreProvider(resource string, attrs hcl.Attributes, schema bool, ds []provider.Diagnostic) {
	if len(s.ignores) == 0 {
		return
	}
	var catalog bool
	for k := range attrs {
		catalog = catalog || len(s.Provider.Constraints(resource, k)) > 0
	}
	rpc := s.Provider.HasRPC(resource) && !slices.ContainsFunc(ds, func(d provider.Diagnostic) bool {
		return d.Code == "TFCK-V009" || d.Code == "TFCK_SCOPE" || d.Severity == "error" && d.Code != "TFCK-V007" && d.Code != "TFCK-V010"
	})
	if p := s.ignoreProvider; p != nil {
		p.schema, p.catalog, p.rpc = p.schema && schema, p.catalog && catalog, p.rpc && rpc
	} else {
		s.ignoreProvider = &providerCoverage{schema, catalog, rpc}
	}
}

func (s *session) ignoreCheckAvailable(code string, deferred map[string]bool) bool {
	if deferred[code] {
		return false
	}
	p := s.ignoreProvider
	switch code {
	case "TFCK_NULL_META":
		return s.Strict && !s.Concrete
	case "TFCK_NULL_USE":
		return !s.Concrete
	case "TFCK_NULL_CONFLICT", "TFCK_NULL_VALIDATION", "TFCK_COMPARE", "TFCK_DEFAULT_INVALID", "TFCK_KEY_COVERAGE", "TFCK_OPTIONAL_USE":
		return !s.Concrete
	case "TFCK_COERCE", "TFCK_OPTIONAL_DEFAULT":
		return s.Strict
	case "TFCK_LIFECYCLE_PATH", "TFCK_EPHEMERAL":
		return p != nil && p.schema
	case "TFCK_REQUIRED", "TFCK_NULL_DEFAULT", "TFCK_OVERRIDE_DEFAULT":
		return s.Concrete
	case "TFCK_INPUT_UNAVAILABLE":
		return false
	case "TFCK_UNUSED":
		return s.Unused != nil
	case "TFCK_RANGE", "TFCK_ENUM":
		return !s.Concrete && p != nil && (p.catalog || p.rpc) && !deferred["TFCK-V011"]
	case "TFCK-V001", "TFCK-V002", "TFCK-V003", "TFCK-V004", "TFCK-V006", "TFCK-V012":
		return p != nil && p.schema
	case "TFCK-V005":
		return p != nil && p.schema && !deferred["TFCK-V008"]
	case "TFCK-V007":
		return p != nil && p.catalog && !deferred["TFCK-V008"] && !deferred["TFCK-V011"]
	case "TFCK-V008":
		return p != nil && (p.schema || p.catalog) && !deferred["TFCK-V011"]
	case "TFCK-V009", "TFCK-V010":
		return p != nil && p.rpc
	case "TFCK-V011":
		return s.Provider.HasVersionedCatalog()
	}
	// Configuration-only checks, including migration and provisioner checks,
	// need no additional capability once the file is known to be complete.
	return knownIgnoreCode(code)
}

func (s *session) applyIgnores() {
	byLine := map[string]map[int][]*inlineIgnore{}
	for file, xs := range s.ignores {
		lines := map[int][]*inlineIgnore{}
		for i := range xs {
			lines[xs[i].line] = append(lines[xs[i].line], &xs[i])
		}
		byLine[file] = lines
	}
	deferred, incomplete := map[string]bool{}, map[string]bool{}
	kept := s.report.Diagnostics[:0]
	for _, d := range s.report.Diagnostics {
		if d.Severity == "deferred" {
			deferred[d.Code] = true
			switch d.Code {
			case "TFCK_EVAL", "TFCK_LIMIT", "TFCK_MODULE", "TFCK_SCOPE", "TFCK_COUNT", "TFCK_KEYS", "TFCK_DYNAMIC":
				incomplete[d.Range.File] = true
			}
		}
		if d.syntaxError || d.Severity == "error" && slices.Contains([]string{"TFCK_COUNT", "TFCK_EACH", "TFCK_DYNAMIC", "TFCK_KEY", "TFCK_META"}, d.Code) {
			incomplete[d.Range.File] = true
		}
		matched := false
		if d.Suppressible() {
			for _, x := range byLine[d.Range.File][d.Range.Line] {
				if !slices.Contains(x.codes, "") && slices.Contains(x.codes, d.Code) {
					x.matched, matched = true, true
				}
			}
		}
		if !matched {
			kept = append(kept, d)
			continue
		}
		s.report.Suppressed = append(s.report.Suppressed, d.ID)
		s.report.InSource = append(s.report.InSource, d)
		if d.Severity == "error" {
			s.report.Errors--
		}
	}
	s.report.Diagnostics = kept
	for file, xs := range s.ignores {
		for _, x := range xs {
			switch {
			case slices.Contains(x.codes, ""):
				s.add("TFCK_IGNORE", "warning", "tfck:ignore requires one or more comma-separated diagnostic codes", x.at)
			case slices.ContainsFunc(x.codes, func(code string) bool { return !knownIgnoreCode(code) }):
				s.add("TFCK_IGNORE", "warning", "Unknown diagnostic code in tfck:ignore", x.at)
			case !x.matched && !x.unchecked && !incomplete[file] && !slices.ContainsFunc(x.codes, func(code string) bool { return !s.ignoreCheckAvailable(code, deferred) }):
				s.add("TFCK_IGNORE", "warning", "tfck:ignore did not suppress a finding", x.at)
			}
		}
	}
}
