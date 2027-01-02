// Package analysis evaluates Terraform module snapshots without reading state.
package analysis

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/mkusaka/tfck/internal/provider"
	"github.com/zclconf/go-cty/cty"
)

type Options struct {
	Cache             *SyntaxCache // Parsed files, for as long as they do not change.
	Disk              *Disk        // Files as they were at the first read, for one command.
	Trace             bool
	FixSources        bool
	Root              string
	Files             map[string][]byte // root-relative names, including overlays for local modules
	Vars              []string
	Strict, Concrete  bool
	IgnoreEnvironment bool              // Concrete editor previews need not use process inputs.
	Rules             map[string]string // Severity by code, or "off"; see ReadRules.
	Provider          *provider.Registry
	Query             string
	Cases             bool            // Also analyze permitted values of root inputs one by one.
	Assumed           map[string]bool // Declarations of which only the type is known, for an excerpt.

	Base       string               // Directory of the same root in a base revision to compare with.
	Source     provider.SourceFacts // About the locked providers, and those of the base revision.
	BaseSource provider.SourceFacts
	// Unused holds what nothing in the repository uses: reasons by absolute
	// directory without symlinks and by address. It is nil if that was not checked.
	Unused     map[string]map[string]string
	assume     *assumption
	settled    bool // Use no schema that the lockfile does not select.
	wholeCases bool // Tests compare this with skipping unaffected declarations.
	*syntaxMemo
}
type Location struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	EndLine   int    `json:"end_line"`
	EndColumn int    `json:"end_column"`
}
type Diagnostic struct {
	Provider        string     `json:"provider,omitempty"`
	ProviderVersion string     `json:"provider_version,omitempty"`
	Address         string     `json:"address,omitempty"`
	Code            string     `json:"code"`
	Severity        string     `json:"severity"`
	Certainty       string     `json:"certainty"`
	Message         string     `json:"message"`
	Range           Location   `json:"range"`
	Related         []Location `json:"related,omitempty"`
	ID              string     `json:"id"`
	Repair          *Repair    `json:"fix,omitempty"`
	NoRepair        string     `json:"fix_skipped,omitempty"` // Why there is none, if one was considered.
	provider.Details
	Cases              []Case   `json:"cases,omitempty"`
	MoreCases          int      `json:"more_cases,omitempty"`
	AllCases           []Case   `json:"-"` // Cases leaves some out, so do not decide by it.
	IdentityConversion bool     `json:"-"`
	SyntaxError        bool     `json:"-"`
	ModuleCall         Location `json:"-"`
}

// Case describes one of the conditions named in a diagnostic message.
type Case struct {
	Inputs          map[string]json.RawMessage `json:"inputs,omitempty"`
	Files           []string                   `json:"files,omitempty"`
	DefaultsOmitted bool                       `json:"defaults_omitted,omitempty"`
	Omitted         []string                   `json:"omitted,omitempty"`
}

// Repair is a change that --fix would make, verified by a second analysis.
type Repair struct {
	Safety string `json:"safety"`
	Edits  []Edit `json:"edits"`
}

type Edit struct {
	Range       Location `json:"range"`
	Replacement string   `json:"replacement"`
}

// Suppressible keeps parse failures and incomplete checks visible.
func (d Diagnostic) Suppressible() bool {
	return !d.SyntaxError && d.Severity != "deferred" && d.Code != "TFCK_EVAL"
}

type Node struct {
	Kind     string `json:"kind"`
	Instance int    `json:"instance,omitempty"`
	Virtual  bool   `json:"virtual,omitempty"`
	Origin   string `json:"origin,omitempty"`

	Nullability  string   `json:"nullability"`
	Address      string   `json:"address"`
	Type         string   `json:"type"`
	Known        bool     `json:"known"`
	Sensitive    bool     `json:"sensitive"`
	Dependencies []string `json:"dependencies"`
	Range        Location `json:"range"`
}
type Report struct {
	Suppressed  []string          `json:"suppressed,omitempty"`
	Version     string            `json:"schema_version"`
	Diagnostics []Diagnostic      `json:"diagnostics"`
	Deferred    int               `json:"deferred"`
	Errors      int               `json:"errors"`
	Nodes       []Node            `json:"-"`
	Answer      *Node             `json:"-"`
	Sources     map[string][]byte `json:"-"`
	LocalDirs   map[string]bool   `json:"-"` // Reached through effective local module calls.
	InSource    []Diagnostic      `json:"-"` // Suppressed results retained for SARIF.
}
type moduleCallSite struct {
	dir  string
	root Location
}
type session struct {
	ruleSource string
	address    string
	reported   int // Attempts to report something, also if nothing came of it.
	rootDir    string
	Options
	ctx         context.Context
	report      Report
	sources     map[string][]byte
	moduleCalls map[string]moduleCallSite
	seen        map[string]bool
	probed      map[probeKey]bool
	possible    int
	expanding   bool // Evaluating count or for_each.
	validating  bool // Evaluating the body of a declaration without instances.
	unevaluated int  // Inside dynamic blocks with unknown elements.
	budget      int
	inner       time.Duration // Spent in declarations that the current one refers to, for Costs.
	// Keep input values unmarked for evaluation. At the output boundary,
	// redact the entire snapshot if any selected input comes from the environment.
	environment    map[string]string
	ignores        map[string][]inlineIgnore
	ignoreProvider *providerCoverage
	static         []staticFinding
	misused        map[string]bool // Lines with a wrong call.
	escapes        map[string]JSONEscapes
}

// Use a cheap ASCII path for normal HCL names. Delegate Unicode handling
// to the parser so that declaration and report validation agree.
func identifier(name string) bool {
	valid, ascii := asciiIdentifier(name)
	// The parser takes any byte after the start of a broken encoding.
	return valid || !ascii && utf8.ValidString(name) && hclsyntax.ValidIdentifier(name)
}

func safeAddress(name string) string {
	if name == "" {
		return ""
	}
	for part := range strings.SplitSeq(name, ".") {
		if !identifier(part) {
			return "<redacted>"
		}
	}
	return name
}

// HCL filenames in reports are slash-separated, relative paths even when
// the host OS uses a different separator. Reject drive and control syntax.
func safeFile(name string) bool {
	tail := name
	for strings.HasPrefix(tail, "../") {
		tail = tail[3:]
	}
	return (tail == name || tail != ".") && fs.ValidPath(tail) && portablePath(tail)
}

func portablePath(name string) bool {
	return !strings.ContainsAny(name, ":\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}
func (s *session) loc(r hcl.Range) Location {
	src := s.sources[r.Filename]
	col := func(p hcl.Pos) int {
		b := src[:min(len(src), max(0, p.Byte))]
		i := len(b)
		for i > 0 && b[i-1] != '\n' {
			i--
		}
		return 1 + utf8.RuneCount(b[i:])
	}
	file := r.Filename
	if file != "" && !safeFile(file) {
		file = "<source>"
	}
	if r.End.Byte < r.Start.Byte { // In unfinished code.
		r.End = r.Start
	}
	if strings.HasSuffix(r.Filename, ".json") { // Line breaks in a string are escapes.
		escapes, ok := s.escapes[r.Filename]
		if !ok {
			if s.escapes == nil {
				s.escapes = map[string]JSONEscapes{}
			}
			escapes = NewJSONEscapes(string(src))
			s.escapes[r.Filename] = escapes
		}
		r.Start.Byte, r.End.Byte = escapes.Raw(r.Start.Byte), escapes.Raw(r.End.Byte)
		line := func(p hcl.Pos) int { return 1 + bytes.Count(src[:min(len(src), max(0, p.Byte))], []byte("\n")) }
		r.Start.Line, r.End.Line = line(r.Start), line(r.End)
	}
	return Location{file, max(1, r.Start.Line), col(r.Start), max(1, r.End.Line), col(r.End)}
}
func (s *session) add(code, level, msg string, r hcl.Range, related ...hcl.Range) {
	s.addDetails(provider.Details{}, code, level, msg, r, related...)
}

// addDetails keeps details out of the ID. A waiver then survives a changed
// input value, and an ID never encodes one.
func (s *session) addDetails(details provider.Details, code, level, msg string, r hcl.Range, related ...hcl.Range) *Diagnostic {
	if inInstalledModule(r.Filename) && advice(code, level) {
		return nil // The caller cannot edit installed code.
	}
	s.reported++
	if s.validating && level != "error" {
		return nil // Advice needs an instance to apply to.
	}
	// A conditional finding holds for every instance or element, if any exists.
	d := Diagnostic{Address: safeAddress(s.address), Code: code, Severity: level, Certainty: findingCertainty(level, s.possible > 0), Message: msg, Range: s.loc(r)}
	if s.ruleSource != "" && strings.HasPrefix(code, "TFCK-V") {
		d.Provider, d.ProviderVersion, _ = s.Provider.DiagnosticProvenance(s.ruleSource, code)
	}
	for _, rr := range related {
		if rr.Filename != "" {
			d.Related = append(d.Related, s.loc(rr))
		}
	}
	raw, _ := json.Marshal(d)
	id := fmt.Sprintf("%x", sha256.Sum256(raw))[:24]
	if s.seen[id] {
		return nil
	}
	s.seen[id] = true
	d.ID = id
	if s.environment != nil {
		switch code {
		case "TFCK_REFERENCE", "TFCK_HIDDEN_ATTRIBUTE", "TFCK_EXTRA", "TFCK_COERCE":
			// These details contain only source names and statically named types.
		default:
			details = provider.Details{}
		}
	}
	d.Details = details
	if strings.HasPrefix(r.Filename, "../") {
		dir := path.Dir(r.Filename)
		for addr := s.address; addr != ""; {
			if site := s.moduleCalls[addr]; site.dir == dir {
				d.ModuleCall = site.root
				break
			}
			i := strings.LastIndexByte(addr, '.')
			if i < 0 {
				break
			}
			addr = addr[:i]
		}
	}
	if level == "deferred" {
		s.report.Deferred++
	}
	if level == "error" {
		s.report.Errors++
	}
	s.report.Diagnostics = append(s.report.Diagnostics, d)
	return &s.report.Diagnostics[len(s.report.Diagnostics)-1]
}
func (s *session) diags(ds hcl.Diagnostics) {
	for _, d := range ds {
		s.hclDiagnostic(d, "", provider.Details{})
	}
}

func (s *session) syntaxDiags(ds hcl.Diagnostics) {
	for _, d := range ds {
		if finding := s.hclDiagnostic(d, "", provider.Details{}); finding != nil {
			finding.SyntaxError = true
		}
	}
}

func (s *session) hclDiagnostic(d *hcl.Diagnostic, msg string, details provider.Details) *Diagnostic {
	if d.Severity != hcl.DiagError {
		return nil
	}
	var r hcl.Range
	if d.Subject != nil {
		r = *d.Subject
	}
	if msg == "" {
		msg = "Invalid configuration"
		switch d.Summary {
		case "Unsupported attribute", "Invalid index", "Unknown variable", "Invalid function argument", "Invalid operand", "Invalid expression", "Inconsistent conditional result types", "Duplicate object key", "Missing required argument", "Unsupported block type", "Unsupported argument", "Call to unknown function", "Function calls not allowed", "Not enough function arguments", "Too many function arguments", "Variables not allowed", "Invalid for expression", "Iteration over null value", "Attribute redefined", "Error in function call", "Incorrect condition type", "Invalid 'for' condition", "Iteration over non-iterable value",
			"Missing map element", "Attempt to get attribute from null value", "Attempt to index null value", "Condition is null", "Null condition", "Null value as key", "Splat of null value", "Incorrect key type", "Invalid template interpolation value", "Invalid object key", "Operation failed", "Ambiguous attribute key":
			msg = d.Summary
		}
	}
	return s.addDetails(details, "TFCK_EXPRESSION", "error", msg, r)
}
func (s *session) node(addr string, v cty.Value, r hcl.Range, deps []string) Node {
	u, marks := v.UnmarkDeep()
	t := "redacted"
	private := len(marks) > 0 || s.environment != nil
	if !private {
		t = provider.TypeName(u.Type())
	}
	status := "maybe_null"
	if private {
		status = "redacted"
	} else if u.IsNull() {
		status = "null"
	} else if u.IsKnown() || u.Range().DefinitelyNotNull() {
		status = "non_null"
	}
	for i, name := range deps {
		deps[i] = safeAddress(name)
	}
	return Node{Kind: "declaration", Nullability: status, Address: safeAddress(addr), Type: t, Known: u.IsWhollyKnown(), Sensitive: len(marks) > 0, Dependencies: deps, Range: s.loc(r)}
}
func (s *session) finish() Report {
	if s.assume == nil { // Cases keep errors apart from warnings.
		s.softenAssumed()
	}
	if s.FixSources {
		s.report.Sources = s.sources
	}
	order := func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Range.File, b.Range.File), cmp.Compare(a.Range.Line, b.Range.Line), cmp.Compare(a.Range.Column, b.Range.Column), cmp.Compare(a.ID, b.ID))
	}
	slices.SortFunc(s.report.Diagnostics, order)
	if len(s.ignores) > 0 {
		s.applyIgnores()
		slices.SortFunc(s.report.Diagnostics, order)
	}
	if len(s.Rules) > 0 {
		s.applyRules()
	}
	return s.report
}
