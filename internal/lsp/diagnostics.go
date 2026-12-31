package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Location uses the CLI's one-based code point positions, with an exclusive end.
type Location struct {
	File                             string
	Line, Column, EndLine, EndColumn int
}

// CanLinkInput checks that a basename in a diagnostic really refers to an
// input in this module. Outside inputs with matching basenames are ambiguous.
func CanLinkInput(root, name string, vars []string, concrete bool) bool {
	if !localName(name) {
		return false
	}
	allowed := concrete && (name == "terraform.tfvars" || name == "terraform.tfvars.json" || strings.HasSuffix(name, ".auto.tfvars") || strings.HasSuffix(name, ".auto.tfvars.json"))
	for _, path := range vars {
		if filepath.Base(path) != name {
			continue
		}
		if path != name && filepath.ToSlash(path) != "./"+name && filepath.FromSlash(path) != filepath.Join(root, name) {
			return false
		}
		allowed = true
	}
	return allowed
}

func localName(name string) bool {
	return filepath.IsLocal(name) && name != "." && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\:") && strings.IndexFunc(name, unicode.IsControl) < 0
}

// A client can navigate to a module-local input without opening it as HCL.
// Read it once per publication, solely for the UTF-16 position conversion.
func inputDocument(root, name string) *document {
	if !localName(name) {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer dir.Close()
	stat, err := dir.Lstat(name)
	if err != nil || !stat.Mode().IsRegular() {
		return nil
	}
	src, err := dir.ReadFile(name)
	if err != nil {
		return nil
	}
	return newDocument(string(src))
}

func (w *workspace) render(root string, di Diagnostic, related bool) (string, object) {
	primary := Location{di.File, di.Line, di.Column, di.EndLine, di.EndColumn}
	target := primary
	anchor := -1
	// An external --var-file may have the same basename as an open input.
	ambiguous := IsInput(di.File) && !di.LinkInput
	external := di.ModuleCall.File != "" && strings.HasPrefix(di.File, "../")
	direct := external && w.externalPath(di.File) != ""
	if direct && w.docs[di.File] == nil && di.ModuleSource != nil {
		w.docs[di.File] = newDocument(string(di.ModuleSource))
	}
	relocated := false
	if _, ok := w.open[di.File]; (!ok && (!direct || w.docs[di.File] == nil)) || ambiguous {
		for i, loc := range di.Related {
			if _, ok := w.open[loc.File]; ok && (!ambiguous || loc.File != di.File) {
				anchor, target = i, loc
				break
			}
		}
		if anchor < 0 {
			if !external || !localName(di.ModuleCall.File) || w.docs[di.ModuleCall.File] == nil {
				return "", nil
			}
			target = di.ModuleCall
		}
		relocated = true
	}
	doc := w.docs[target.File]
	if doc == nil {
		return "", nil
	}
	location := func(d *document, loc Location) span {
		if loc == primary {
			return d.diagnostic(di)
		}
		return d.diagnostic(Diagnostic{Line: loc.Line, Column: loc.Column, EndLine: loc.EndLine, EndColumn: loc.EndColumn})
	}
	severity := map[string]int{"warning": 2, "info": 3, "deferred": 3, "hint": 4}[di.Severity]
	r := location(doc, target)
	var msg strings.Builder
	msg.WriteString(di.Message)
	data := object{}
	if di.ID != "" {
		data["id"], data["certainty"] = di.ID, di.Certainty
	}
	if di.Address != "" {
		data["address"] = di.Address
	}
	if di.Provider != "" {
		data["provider"], data["provider_version"] = di.Provider, di.ProviderVersion
	}
	for _, detail := range [...]struct{ key, label, value string }{
		{"expected", "Expected", di.Expected}, {"actual", "Actual", di.Actual},
		{"suggestion", "Suggestion", di.Suggestion}, {"provider_message", "Provider message", di.ProviderMessage},
	} {
		if detail.value != "" {
			data[detail.key] = detail.value
			msg.WriteString("\n" + detail.label + ": " + shortDetail(detail.value))
		}
	}
	if relocated {
		data["relocated"] = true
	} else if b, ok := w.diagnosticBuffer(target.File); ok {
		if di.Suggestion != "" {
			data["editGuard"] = editGuard(doc, b, r, di.Code, di.Suggestion)
		}
		if di.Severity == "warning" && di.Code != "TFCK_IGNORE" && di.Code != "TFCK_CONFIG" && hclsyntax.ValidIdentifier(di.Code) &&
			(strings.HasPrefix(di.Code, "TFCK_") || strings.HasPrefix(di.Code, "TFCK-V")) {
			data["ignoreGuard"] = editGuard(doc, b, r, di.Code, ignoreAction)
		}
	}
	item := object{"range": r, "severity": max(1, severity), "source": "tfck", "code": di.Code, "message": msg.String()}
	if len(data) > 0 {
		item["data"] = data
	}
	if related {
		var links []object
		link := func(loc Location, message string) {
			if !localName(loc.File) {
				return
			}
			d := w.docs[loc.File]
			if d == nil {
				return
			}
			uri := w.open[loc.File].uri
			if uri == "" {
				uri = fileURI(filepath.Join(root, loc.File))
			}
			links = append(links, object{"location": object{"uri": uri, "range": location(d, loc)}, "message": message})
		}
		if anchor >= 0 && !ambiguous {
			if _, loaded := w.docs[primary.File]; !loaded && di.LinkInput {
				w.docs[primary.File] = inputDocument(root, primary.File)
			}
			link(primary, "Original diagnostic location")
		}
		for i, loc := range di.Related {
			if i != anchor && (!ambiguous || loc.File != di.File) {
				link(loc, "Related expression")
			}
		}
		if len(links) > 0 {
			item["relatedInformation"] = links
		}
	}
	return target.File, item
}

func shortDetail(s string) string {
	var line strings.Builder
	n := 0
	for _, r := range s {
		if n == 120 {
			line.WriteString("...")
			break
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		line.WriteRune(r)
		n++
	}
	return line.String()
}
