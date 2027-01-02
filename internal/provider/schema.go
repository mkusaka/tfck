// Package provider checks Terraform configurations without reading state.
// RPC is disabled until the caller explicitly attaches a trusted executable.
package provider

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/mkusaka/tfck/internal/marks"
	"github.com/mkusaka/tfck/internal/provider/source"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/function"
)

type Registry struct {
	cached     *schemaCache
	types      map[string]*block
	plain      map[string][]map[string]*block
	bindings   map[string]string
	attached   map[string]bool
	provenance map[string]origin
	blocked    map[string]string
	rules      map[string]map[string][]Constraint
	clients    []*connection
	source     map[string]source.Facts
	sourced    *sync.Map // Blocks with limits from source, by resource key, and facts about assumed versions.

	sourceVersions map[string]string // Locked providers whose source was read.
}

type Diagnostic struct {
	Code, Severity, Attribute, Message string
	Possible                           bool
	Details
	Source   int // caller's source for the innermost block that can be identified
	topLevel bool
	untyped  bool // Only the type of an unknown value is wrong.
	rpcPath  *tftypes.AttributePath
}

// NestedBlocks keeps representative blocks out of expression evaluation and
// distinguishes them from real blocks when checking cardinality.
type NestedBlocks map[string]BlockGroup

type BlockGroup struct {
	Instances    []BlockInstance
	UnknownCount bool // The materialized instances do not represent the whole group.
	Argument     bool // There is an argument with the name as well.
	// Bounds on additional blocks, before any provider-side deduplication.
	// A zero maximum with UnknownCount means unbounded.
	AdditionalMin, AdditionalMax uint64
}

type BlockInstance struct {
	Value, Label cty.Value
	Children     NestedBlocks
	Sample       bool
	Source       int
}

func (item BlockInstance) labelKey() (string, bool) {
	label := item.Label
	if label == cty.NilVal || label.IsMarked() || !label.IsKnown() || label.IsNull() {
		return "", false
	}
	return label.AsString(), true
}

type block struct {
	fields    map[string]field
	sensitive bool // Reports hide some value in it, which can be write-only.
	marked    bool // References to some value in it are sensitive.
	// deprecated applies to the resource type itself.
	deprecated   bool
	required     []string
	ty           cty.Type
	identity     cty.Type
	functions    map[string]function.Function
	groups       map[string][]Constraint // From the source, by argument in this object.
	objectGroups []Constraint            // From validators on this object itself.
	rpc          func(context.Context, string, cty.Value, cty.Type, bool) []Diagnostic
}

type field struct {
	ty                                                                              cty.Type
	required, computed, readOnly, deprecated, isBlock, sensitive, marked, writeOnly bool
	mode                                                                            string
	nested                                                                          *block
	min, max                                                                        uint64
	allowZero                                                                       bool // A source validator applies the minimum only to nonempty blocks.
	documented                                                                      *Constraint
	limits                                                                          []Constraint // From the source of the provider.
	elements                                                                        []Constraint // The same for the elements of a collection.
	dynamic                                                                         bool         // Some part has no fixed type.
	fills                                                                           bool         // The provider can compute some part of a configured value.
}

var invalidSchema = errors.New("invalid or ambiguous provider schema")

// decodeType is needed because cty panics if an object type lists an optional
// attribute that it does not have.
func decodeType(raw []byte, ty *cty.Type) (err error) {
	defer func() {
		if recover() != nil {
			err = invalidSchema
		}
	}()
	return ty.UnmarshalJSON(raw)
}

// Decode the underlying representation in a single pass, then run the same
// version validation as ProviderSchemas.UnmarshalJSON. Large snapshots repeat
// short type descriptions thousands of times. Bound reuse to this document
// and leave all type interpretation to cty.
func decodeSchemas(data []byte) (*tfjson.ProviderSchemas, error) {
	type document tfjson.ProviderSchemas
	var schema tfjson.ProviderSchemas
	cache := make(map[string]cty.Type)
	types := jsonv2.UnmarshalFunc(func(raw []byte, ty *cty.Type) error {
		if len(raw) > 64 {
			return decodeType(raw, ty)
		}
		if known, ok := cache[string(raw)]; ok {
			*ty = known
			return nil
		}
		if err := decodeType(raw, ty); err != nil {
			return err
		}
		if len(cache) < 128 {
			cache[string(raw)] = *ty
		}
		return nil
	})
	err := jsonv2.Unmarshal(data, (*document)(&schema), json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(types))
	if err != nil || schema.Validate() != nil || schema.Schemas == nil {
		return nil, invalidSchema
	}
	return &schema, nil
}

func Load(schemaPath, catalogPath string) (*Registry, error) {
	r := &Registry{types: make(map[string]*block)}
	if schemaPath != "" {
		b, err := os.ReadFile(schemaPath)
		if err != nil {
			return nil, invalidSchema
		}
		schema, err := decodeSchemas(b)
		if err != nil {
			return nil, err
		}
		seen := make(map[string]bool)
		for source, p := range schema.Schemas {
			address := SourceAddress(source)
			if p == nil || address == "" || seen[address] {
				return nil, invalidSchema
			}
			seen[address] = true
			var rawConfig *tfjson.SchemaBlock
			if p.ConfigSchema != nil {
				rawConfig = p.ConfigSchema.Block
				if rawConfig == nil {
					return nil, invalidSchema
				}
			}
			config, err := compileConfig(rawConfig, p.Functions)
			if err != nil {
				return nil, err
			}
			r.types[ConfigurationKey(address)] = config
			for name, s := range p.ActionSchemas {
				if s == nil || name == "" {
					return nil, invalidSchema
				}
				typ, err := compile(s.Block)
				if err != nil {
					return nil, err
				}
				r.types[ResourceKey(address, "action."+name)] = typ
			}
			for prefix, group := range map[string]map[string]*tfjson.Schema{"": p.ResourceSchemas, "data.": p.DataSourceSchemas, "ephemeral.": p.EphemeralResourceSchemas} {
				for name, s := range group {
					if s == nil || name == "" {
						return nil, invalidSchema
					}
					typ, err := compile(s.Block)
					if err != nil {
						return nil, err
					}
					if identity := p.ResourceIdentitySchemas[name]; prefix == "" && identity != nil {
						fields := make(map[string]cty.Type, len(identity.Attributes))
						var optional []string
						for name, attr := range identity.Attributes {
							if attr == nil || attr.IdentityType == cty.NilType {
								return nil, invalidSchema
							}
							fields[name] = attr.IdentityType
							if !attr.RequiredForImport {
								optional = append(optional, name)
							}
						}
						typ.identity = cty.ObjectWithOptionalAttrs(fields, optional)
					}
					r.types[ResourceKey(address, prefix+name)] = typ
				}
			}
		}
	}
	for name, attrs := range map[string]map[string]*tfjson.SchemaAttribute{
		"terraform_data": {
			"id":               {AttributeType: cty.String, Computed: true},
			"input":            {AttributeType: cty.DynamicPseudoType, Optional: true},
			"output":           {AttributeType: cty.DynamicPseudoType, Computed: true},
			"triggers_replace": {AttributeType: cty.DynamicPseudoType, Optional: true},
		},
		"data.terraform_remote_state": {
			"backend":   {AttributeType: cty.String, Required: true},
			"config":    {AttributeType: cty.DynamicPseudoType, Optional: true},
			"defaults":  {AttributeType: cty.DynamicPseudoType, Optional: true},
			"outputs":   {AttributeType: cty.DynamicPseudoType, Computed: true},
			"workspace": {AttributeType: cty.String, Optional: true},
		},
	} {
		key := ResourceKey(builtinTerraform, name)
		if r.types[key] == nil {
			r.types[key], _ = compile(&tfjson.SchemaBlock{Attributes: attrs})
		}
	}
	if data := r.types[ResourceKey(builtinTerraform, "terraform_data")]; schemaPath == "" {
		// The store block is new in Terraform 1.16.
		store := field{isBlock: true}
		_ = store.nest(&tfjson.SchemaBlock{Attributes: map[string]*tfjson.SchemaAttribute{
			"input":            {AttributeType: cty.DynamicPseudoType, Optional: true, WriteOnly: true},
			"output":           {AttributeType: cty.DynamicPseudoType, Computed: true},
			"replace":          {AttributeType: cty.Bool, Optional: true},
			"sensitive":        {AttributeType: cty.Bool, Optional: true},
			"sensitive_output": {AttributeType: cty.DynamicPseudoType, Computed: true, Sensitive: true},
			"version":          {AttributeType: cty.DynamicPseudoType, Optional: true},
		}}, tfjson.SchemaNestingModeSingle, 0, 1)
		data.fields["store"] = store
		attrs := maps.Clone(data.ty.AttributeTypes())
		attrs["store"] = store.ty
		data.ty = cty.Object(attrs)
	}
	r.types[ResourceKey(builtinTerraform, "terraform_data")].identity = cty.Object(map[string]cty.Type{"id": cty.String})
	if catalogPath != "" {
		if err := r.loadCatalog(catalogPath); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// BlockHeaders gives the JSON parser the block/attribute distinction at a schema path.
func (r *Registry) BlockHeaders(key string, path []string) *hcl.BodySchema {
	b := r.schema(key)
	for _, name := range path {
		if b == nil {
			break
		}
		b = b.fields[name].nested
	}
	schema := &hcl.BodySchema{}
	if b != nil {
		for name, f := range b.fields {
			if f.isBlock {
				h := hcl.BlockHeaderSchema{Type: name}
				if f.mode == "map" {
					h.LabelNames = []string{"key"}
				}
				schema.Blocks = append(schema.Blocks, h)
			}
		}
	}
	return schema
}

func compile(s *tfjson.SchemaBlock) (*block, error) {
	if s == nil {
		return nil, invalidSchema
	}
	b := &block{fields: make(map[string]field, len(s.Attributes)+len(s.NestedBlocks)), deprecated: s.Deprecated}
	types := make(map[string]cty.Type, len(s.Attributes)+len(s.NestedBlocks))
	for name, a := range s.Attributes {
		if a == nil || name == "" {
			return nil, invalidSchema
		}
		f := field{ty: a.AttributeType, required: a.Required, computed: a.Computed, readOnly: a.Computed && !a.Optional, deprecated: a.Deprecated, sensitive: a.Sensitive || a.WriteOnly, marked: a.Sensitive, writeOnly: a.WriteOnly}
		if n := a.AttributeNestedType; n != nil {
			if f.ty != cty.NilType {
				return nil, invalidSchema
			}
			if err := f.nest(&tfjson.SchemaBlock{Attributes: n.Attributes}, n.NestingMode, n.MinItems, n.MaxItems); err != nil {
				return nil, err
			}
		}
		if f.ty == cty.NilType {
			return nil, invalidSchema
		}
		if !f.readOnly {
			f.documented = documentedConstraint(f.ty, a.Description)
		}
		if f.nested == nil {
			f.dynamic, f.fills = f.ty.HasDynamicTypes(), f.computed
		}
		types[name], b.fields[name] = f.ty, f
	}
	for name, n := range s.NestedBlocks {
		if n == nil || name == "" || types[name] != cty.NilType {
			return nil, invalidSchema
		}
		f := field{isBlock: true}
		if err := f.nest(n.Block, n.NestingMode, n.MinItems, n.MaxItems); err != nil {
			return nil, err
		}
		f.deprecated = n.Block.Deprecated
		types[name], b.fields[name] = f.ty, f
	}
	if t, ok := b.fields["timeouts"]; ok {
		t.nested.limitTimeouts()
	}
	for name, f := range b.fields {
		if f.sensitive || f.nested != nil && f.nested.sensitive {
			b.sensitive = true
		}
		if f.marked || f.nested != nil && f.nested.marked {
			b.marked = true
		}
		if f.required || f.min > 0 {
			b.required = append(b.required, name)
		}
	}
	b.ty = cty.Object(types)
	return b, nil
}

// limitTimeouts applies what both SDKs demand of their timeouts block, and no
// schema states. The older one notices only when it plans.
func (b *block) limitTimeouts() {
	if b == nil {
		return
	}
	for name, f := range b.fields {
		if f.ty != cty.String || !slices.Contains([]string{"create", "read", "update", "delete", "default", "invoke", "open", "renew", "close"}, name) {
			return
		}
	}
	for name, f := range b.fields {
		f.limits = []Constraint{{Kind: "format", Pattern: "duration"}}
		b.fields[name] = f
	}
}

func (f *field) nest(s *tfjson.SchemaBlock, mode tfjson.SchemaNestingMode, min, max uint64) error {
	b, err := compile(s)
	if err != nil {
		return err
	}
	f.nested, f.mode, f.min, f.max = b, string(mode), min, max
	f.fills = f.computed
	for _, child := range b.fields {
		f.dynamic, f.fills = f.dynamic || child.dynamic, f.fills || child.fills
	}
	switch f.mode {
	case "single", "group":
		f.ty = b.ty
	case "list":
		f.ty = cty.List(b.ty)
	case "set":
		f.ty = cty.Set(b.ty)
	case "map":
		f.ty = cty.Map(b.ty)
	default:
		return invalidSchema
	}
	return nil
}

func (r *Registry) Type(resource string) cty.Type {
	if b := r.schema(resource); b != nil && b.ty != cty.NilType {
		return b.ty
	}
	return cty.DynamicPseudoType
}

// Computed reports whether the provider can supply an omitted attribute.
func (r *Registry) Computed(resource, attribute string) bool {
	b := r.schema(resource)
	return b != nil && b.fields[attribute].computed
}

func (r *Registry) Validate(ctx context.Context, resource string, attrs map[string]cty.Value) []Diagnostic {
	return r.ValidateBlocks(ctx, resource, attrs, nil)
}

func (r *Registry) ValidateBlocks(ctx context.Context, resource string, attrs map[string]cty.Value, blocks NestedBlocks) []Diagnostic {
	var ds diagnostics
	b := r.schema(resource)
	_, typ := resourceParts(resource)
	if b != nil {
		ds = b.validate(ctx, typ, attrs, blocks)
		if b.deprecated && b.rpc == nil { // A live provider explains it in a warning.
			ds = append(ds, Diagnostic{Code: "TFCK-V004", Severity: "warning", Message: "Deprecated provider type."})
		}
	}
	catalog := r.catalogKey(resource)
	if b != nil {
		b.checkGroups("", attrs, blocks, r.rules[catalog], &ds)
	}
	if typ == configName && b != nil && b.rpc == nil {
		facts := r.facts(qualifiedResource(resource))
		if facts.Config || !slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Severity == "error" }) {
			if message := configurationDeferred(facts, attrs, blocks); message != "" {
				ds = append(ds, Diagnostic{Code: "TFCK_SCOPE", Severity: "deferred", Message: message})
			}
		}
	}
	if reason := r.blocked[catalog]; reason != "" {
		ds = append(ds, Diagnostic{Code: "TFCK-V011", Severity: "deferred", Message: reason})
	}
	for name, rules := range r.rules[catalog] {
		start := len(ds)
		for _, rule := range rules {
			rule.check(name, attrs, &ds)
		}
		for i := start; i < len(ds); i++ {
			if b != nil && b.fields[name].sensitive {
				ds[i].Actual = ""
			}
			if !hclsyntax.ValidIdentifier(name) {
				ds[i].Attribute = ""
			}
		}
	}
	slices.SortFunc(ds, func(a, b Diagnostic) int {
		return cmp.Or(cmp.Compare(a.Attribute, b.Attribute), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Severity, b.Severity), cmp.Compare(a.Message, b.Message),
			cmp.Compare(boolOrder(a.Possible), boolOrder(b.Possible)),
			cmp.Compare(a.Expected, b.Expected), cmp.Compare(a.Actual, b.Actual), cmp.Compare(a.Suggestion, b.Suggestion), cmp.Compare(a.ProviderMessage, b.ProviderMessage), cmp.Compare(a.Source, b.Source))
	})
	// Keep exact-path evidence when collapsing identical redacted diagnostics.
	n := 0
	for _, d := range ds {
		d.nameAttribute()
		if d.untyped && d.Possible {
			d.Severity = "warning" // Terraform has no type for the iterator of an unknown collection.
		}
		d.untyped = false
		if n > 0 {
			prev := &ds[n-1]
			same := *prev
			same.topLevel = d.topLevel
			if same == d {
				prev.topLevel = prev.topLevel || d.topLevel
				continue
			}
		}
		ds[n] = d
		n++
	}
	return ds[:n]
}

// ValidateAbsent checks the written content of a dynamic block that has no
// entries. Terraform only looks at it once there is an entry.
func (r *Registry) ValidateAbsent(ctx context.Context, resource, path string, item BlockInstance) []Diagnostic {
	b := r.schema(resource)
	for name := range strings.SplitSeq(strings.TrimSuffix(path, "."), ".") {
		if b == nil {
			return nil
		}
		b = b.fields[name].blockForm().nested
	}
	if b == nil || ctx.Err() != nil {
		return nil
	}
	var ds diagnostics
	b.normalizeBlocks(path, blockAttributes(item.Value), item.Children, &ds, false, nil)
	ds = slices.DeleteFunc(ds, func(d Diagnostic) bool { return d.Severity != "error" })
	for i := range ds {
		d := &ds[i]
		d.nameAttribute()
		d.Severity, d.Possible = "warning", true
		d.Message = strings.TrimSuffix(d.Message, ".") + ", once the collection of this dynamic block has entries."
	}
	return ds
}

func (d *Diagnostic) nameAttribute() {
	for part := range strings.SplitSeq(d.Attribute, ".") {
		if !hclsyntax.ValidIdentifier(part) {
			return
		}
	}
	if d.Code == "TFCK-V001" {
		d.Message = "Unsupported provider argument or block " + d.Attribute + "."
	} else {
		d.Message = strings.TrimSuffix(d.Message, ".") + " (" + d.Attribute + ")."
	}
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

func suppliedMarks(attrs map[string]cty.Value, blocks NestedBlocks) bool {
	for _, v := range attrs {
		if v != cty.NilVal && v.ContainsMarked() {
			return true
		}
	}
	for _, group := range blocks {
		for _, item := range group.Instances {
			if item.Value.ContainsMarked() || item.Label != cty.NilVal && item.Label.ContainsMarked() || suppliedMarks(nil, item.Children) {
				return true
			}
		}
	}
	return false
}

func (b *block) validate(ctx context.Context, resource string, attrs map[string]cty.Value, blocks NestedBlocks) diagnostics {
	if resource == configName {
		// Provider configuration decoding requires the argument to be written,
		// not non-null. A live validator can still reject its null value.
		view := *b
		view.required = slices.DeleteFunc(slices.Clone(b.required), func(name string) bool {
			v := attrs[name]
			return !b.fields[name].isBlock && v != cty.NilVal && v.IsNull()
		})
		b = &view
	}
	var ds diagnostics
	var unknown map[string]bool
	if b.rpc != nil && len(blocks) > 0 {
		unknown = make(map[string]bool)
	}
	config := b.normalizeBlocks("", attrs, blocks, &ds, b.rpc != nil, unknown)
	if slices.ContainsFunc(ds, func(d Diagnostic) bool { return d.Severity == "error" }) {
		return ds
	}
	if b.rpc != nil {
		// Normalization adds schema marks but can replace marked nulls and labels.
		config, marks := config.UnmarkDeep()
		showDetails := rpcDetailsAllowed(suppliedMarks(attrs, blocks), len(marks) > 0)
		for _, d := range b.rpc(ctx, resource, config, b.ty, showDetails) {
			if resource == configName && d.Code == "TFCK-V009" {
				d.Code, d.Message = "TFCK_SCOPE", "Provider configuration validation RPC did not complete."
			}
			_, endsAtAttribute := rpcAttribute(d.rpcPath.LastStep())
			descendant := false
			for path := range unknown {
				if strings.HasPrefix(d.Attribute, path+".") {
					descendant = true
					break
				}
			}
			severity, possible := rpcCountFinding(d.Severity, d.Attribute == "" && len(unknown) > 0, unknown[d.Attribute], descendant, endsAtAttribute)
			if severity != d.Severity {
				d.Severity = severity
				d.Message = "Provider validation depends on an unknown block count."
				d.Details = Details{}
			}
			d.Possible = d.Possible || possible
			if !showDetails && d.Attribute != "" && !schemaPath(b.ty, d.Attribute) {
				// A provider can also echo a value in an attribute step.
				d.Attribute, d.topLevel = "", false
			}
			d.Source = b.rpcSource(blocks, d.rpcPath)
			d.rpcPath = nil
			if d.Severity == "error" {
				// The provider's own finding replaces the one from its description.
				ds = slices.DeleteFunc(ds, func(x Diagnostic) bool { return x.Code == "TFCK-V012" && x.Attribute == d.Attribute })
			}
			ds = append(ds, d)
		}
	}
	return ds
}

// Only names supplied by the static schema may survive a redacted response.
func schemaPath(ty cty.Type, path string) bool {
	for name := range strings.SplitSeq(path, ".") {
		for ty.IsCollectionType() {
			ty = ty.ElementType()
		}
		if !ty.IsObjectType() || !ty.HasAttribute(name) {
			return false
		}
		ty = ty.AttributeType(name)
	}
	return true
}

type diagnostics []Diagnostic

func (ds *diagnostics) fail(code, name, message string, details Details) {
	*ds = append(*ds, Diagnostic{Code: code, Severity: "error", Attribute: name, Message: message, Details: details})
}

func (ds *diagnostics) deferCheck(name string) {
	*ds = append(*ds, Diagnostic{Code: "TFCK-V008", Severity: "deferred", Attribute: name, Message: "A provider constraint depends on an unknown value."})
}

func (ds *diagnostics) possibleSince(start int) {
	for i := start; i < len(*ds); i++ {
		(*ds)[i].Possible = true
	}
}

func (b *block) normalize(prefix string, attrs map[string]cty.Value, ds *diagnostics, materialize bool) cty.Value {
	return b.normalizeBlocks(prefix, attrs, nil, ds, materialize, nil)
}

func (b *block) normalizeBlocks(prefix string, attrs map[string]cty.Value, blocks NestedBlocks, ds *diagnostics, materialize bool, unknown map[string]bool) cty.Value {
	// Offline checks only need supplied values and fields with a presence constraint.
	var out map[string]cty.Value
	if materialize {
		out = make(map[string]cty.Value, len(b.fields))
	}
	for name, v := range attrs {
		f, ok := b.fields[name]
		group, blocksSupplied := blocks[name]
		path, start := fieldPath(prefix, name), len(*ds)
		if !ok {
			details := Names(name, maps.Keys(b.fields))
			if !b.fields[details.Suggestion].sensitive {
				details.Actual = Display(v)
			}
			if prefix != "" && v != cty.NilVal && v.ContainsMarked() {
				details.Suggestion = ""
			}
			ds.fail("TFCK-V001", path, "Unsupported provider argument or block.", details)
		} else {
			if blocksSupplied {
				// Some SDK schemas expose blocks as collection-valued attributes.
				f = f.blockForm()
			}
			if group.Argument && f.isBlock {
				ds.fail("TFCK-V001", path, "This is a block, not an argument.", Details{Expected: name + " { ... }", Actual: name + " = ..."})
			}
			if blocksSupplied && f.nested != nil {
				f.checkFlags(path, cty.NilVal, ds)
				marks := v.Marks()
				if f.sensitive {
					marks = cty.NewValueMarks(marks, "sensitive")
				}
				v = f.coerceBlocks(path, group, marks, ds, materialize, unknown)
				if materialize {
					v = v.WithMarks(marks)
				}
			} else if f.isBlock && blocks != nil && v != cty.NilVal {
				// Terraform rejects the argument itself, whatever its value is.
				// Without blocks, the caller gives them as values.
				ds.fail("TFCK-V001", path, "This is a block, not an argument.", Details{Expected: name + " { ... }", Actual: name + " = ..."})
				v = f.empty()
			} else if v != cty.NilVal && !v.IsNull() {
				v = f.validate(path, v, ds)
			} else if materialize {
				v = f.empty()
			}
			if materialize {
				out[name] = v
			}
		}
		if len(*ds) > start && group.UnknownCount && !slices.ContainsFunc(group.Instances, func(i BlockInstance) bool { return !i.Sample }) {
			for i := start; i < len(*ds); i++ {
				d := &(*ds)[i]
				// A group cardinality error applies even if no representative exists.
				if d.Attribute != path || d.Code != "TFCK-V005" {
					d.Possible = true
				}
			}
		}
	}
	for _, name := range b.required {
		if v := attrs[name]; v == cty.NilVal || v.IsNull() {
			f := b.fields[name]
			ds.fail("TFCK-V002", fieldPath(prefix, name), "Required provider argument or block is missing.", Details{Expected: "required " + TypeName(f.ty), Actual: Display(v)})
		}
	}
	if !materialize {
		return cty.NilVal
	}
	for name, f := range b.fields {
		if _, ok := out[name]; !ok {
			out[name] = f.empty()
		}
	}
	return cty.ObjectVal(out)
}

func fieldPath(prefix, name string) string {
	if strings.Contains(name, ".") {
		// A single invalid name must not be mistaken for several identifiers.
		name = "\x00"
	}
	return prefix + name
}

func (f field) checkFlags(path string, v cty.Value, ds *diagnostics) {
	if !f.readOnly && !f.deprecated {
		return
	}
	configured, possible := presence(v)
	// Terraform takes an unknown value for a configured one, even if it turns
	// out to be null. It looks into dynamic blocks later, when it knows more.
	if f.readOnly && (configured || v == cty.NilVal || possible && !strings.Contains(path, ".")) {
		ds.fail("TFCK-V003", path, "Computed provider attribute cannot be configured.", Details{Expected: "omit this argument", Actual: Display(v)})
	}
	if f.deprecated && (configured || v == cty.NilVal) {
		*ds = append(*ds, Diagnostic{Code: "TFCK-V004", Severity: "warning", Attribute: path, Message: "Deprecated provider attribute.", Expected: "non-deprecated argument", Actual: Display(v)})
	}
}

func (f field) validate(path string, v cty.Value, ds *diagnostics) cty.Value {
	if f.sensitive || !v.IsKnown() && f.nested != nil && f.nested.sensitive {
		v = v.Mark("sensitive")
	}
	f.checkFlags(path, v, ds)
	v = f.coerce(path, v, ds)
	f.checkDocumented(path, v, ds)
	return v
}

func (f field) blockForm() field {
	if f.nested != nil || !(f.ty.IsListType() || f.ty.IsSetType()) || !f.ty.ElementType().IsObjectType() {
		return f
	}
	ty := f.ty.ElementType()
	fields := make(map[string]field, len(ty.AttributeTypes()))
	for name, child := range ty.AttributeTypes() {
		fields[name] = field{ty: child, dynamic: child.HasDynamicTypes()}
	}
	f.nested = &block{fields: fields, ty: ty}
	f.mode = "list"
	if f.ty.IsSetType() {
		f.mode = "set"
	}
	f.dynamic = ty.HasDynamicTypes()
	return f
}

// coerceBlocks checks a group of blocks. The value is only valid if it is asked
// for, since building large nested types costs more than all checks.
func (f field) coerceBlocks(path string, group BlockGroup, outerMarks cty.ValueMarks, ds *diagnostics, materialize bool, unknown map[string]bool) cty.Value {
	if group.UnknownCount && unknown != nil {
		unknown[path] = true
	}
	one := f.mode == "single" || f.mode == "group"
	minItems, maxItems := f.min, f.max
	if one {
		maxItems = 1
		if f.required {
			minItems = max(minItems, 1)
		}
	}
	distinct := f.mode == "set" && (minItems > 0 || maxItems > 0)
	build := materialize || distinct || f.dynamic
	var list, knownSet, realSet []cty.Value
	var realCount uint64
	firstReal := cty.NilVal
	keyed := map[string]cty.Value{}
	used := map[string]bool{}
	if f.mode == "map" {
		for _, item := range group.Instances {
			if key, ok := item.labelKey(); !item.Sample && ok {
				used[key] = true
			}
		}
	}
	for i, item := range group.Instances {
		start := len(*ds)
		raw := item.Value.WithMarks(outerMarks)
		attrs := blockAttributes(raw)
		v := f.nested.normalizeBlocks(path+".", attrs, item.Children, ds, build, unknown)
		if !item.Sample {
			f.nested.checkGroups(path+".", attrs, item.Children, nil, ds)
		}
		if build {
			v = v.WithSameMarks(raw)
		}
		for i := start; i < len(*ds); i++ {
			if (*ds)[i].Source == 0 {
				(*ds)[i].Source = item.Source
			}
		}
		if item.Sample {
			ds.possibleSince(start)
		} else {
			realCount++
			if firstReal == cty.NilVal {
				firstReal = v
			}
			if distinct {
				if item.Value.IsWhollyKnown() && v.IsWhollyKnown() {
					unmarked, _ := v.UnmarkDeep()
					knownSet = append(knownSet, unmarked)
					realSet = append(realSet, unmarked)
				} else {
					realSet = append(realSet, cty.UnknownVal(f.nested.ty))
				}
			}
		}
		if f.mode == "map" {
			// A symbolic label needs a wire key but must not replace a real block.
			key, knownLabel := item.labelKey()
			if _, exists := keyed[key]; !knownLabel || exists || item.Sample && used[key] {
				key = strconv.Itoa(i)
				for used[key] {
					key += "_"
				}
				used[key] = true
			}
			keyed[key] = v
		} else {
			list = append(list, v)
		}
	}
	lower, upper := realCount, realCount
	if len(realSet) > 0 {
		lower = 1
		if !f.dynamic {
			upper = uint64(cty.SetVal(realSet).LengthInt())
			if len(knownSet) > 0 {
				lower = uint64(cty.SetVal(knownSet).LengthInt())
			}
		}
	}
	unbounded := group.UnknownCount && group.AdditionalMax == 0
	if group.UnknownCount {
		// Additional blocks may duplicate one another or a real block.
		var over bool
		lower, upper, over = blockCounts(lower, upper, group.AdditionalMin, group.AdditionalMax, f.mode == "set" || f.mode == "map")
		unbounded = unbounded || over
	}
	if f.allowZero && lower == 0 {
		minItems = 0
	}
	switch fail, deferCheck := blockCardinality(lower, upper, minItems, maxItems, unbounded); {
	case fail:
		show := !group.UnknownCount && lower == upper && len(outerMarks) == 0 && !f.nested.sensitive && !suppliedMarks(nil, NestedBlocks{path: group})
		f.badCount(path, int(lower), show, ds)
	case deferCheck && !f.allowZero:
		ds.deferCheck(path)
	}
	if !build {
		return cty.NilVal
	}
	if len(group.Instances) == 0 && group.UnknownCount {
		v := cty.UnknownVal(f.ty)
		if f.nested.sensitive {
			v = marks.Maybe(v, "sensitive")
		}
		return v
	}
	if one {
		// shortcut: Single RPC fields carry the real block first; validating both would need another payload.
		if firstReal != cty.NilVal {
			return marks.WithPossible(firstReal, cty.TupleVal(list))
		}
		if len(list) == 0 {
			return f.empty()
		}
		return list[0]
	}
	var raw cty.Value
	if f.mode == "map" {
		raw = cty.ObjectVal(keyed)
	} else {
		raw = cty.TupleVal(list)
	}
	result, err := convertValue(raw, f.ty)
	if err != nil {
		return mismatch(path, f.ty, raw, ds)
	}
	return result
}

// convertValue is convert.Convert for the large types of nested blocks. That
// compares, copies and unifies whole types at every level, although most
// elements already have the element type.
func convertValue(v cty.Value, t cty.Type) (cty.Value, error) {
	if out, ok := convertElements(v, t); ok {
		return out, nil
	}
	return convert.Convert(v, t)
}

// convertElements only succeeds with a value of exactly the type t.
func convertElements(v cty.Value, t cty.Type) (cty.Value, bool) {
	if v == cty.NilVal || v.IsMarked() {
		return v, false
	}
	from := v.Type()
	if !v.IsKnown() || v.IsNull() {
		switch {
		case sameType(from, t):
			return v, true
		case from != cty.DynamicPseudoType || t.IsObjectType() && len(t.OptionalAttributes()) > 0:
			return v, false
		case v.IsKnown():
			return cty.NullVal(t), true
		case v.Range().DefinitelyNotNull():
			return cty.UnknownVal(t).RefineNotNull(), true
		}
		return cty.UnknownVal(t), true
	}
	element := func(v cty.Value, t cty.Type) (cty.Value, bool) {
		if out, ok := convertElements(v, t); ok {
			return out, true
		}
		out, err := convert.Convert(v, t)
		return out, err == nil && sameType(out.Type(), t)
	}
	switch {
	case from.IsTupleType() && (t.IsListType() || t.IsSetType()) && from.Length() > 0:
		items := v.AsValueSlice()
		for i, item := range items {
			var ok bool
			if items[i], ok = element(item, t.ElementType()); !ok {
				return v, false
			}
		}
		if t.IsSetType() {
			return cty.SetVal(items), true
		}
		return cty.ListVal(items), true
	case from.IsObjectType() && t.IsObjectType():
		want := t.AttributeTypes()
		if len(t.OptionalAttributes()) > 0 || len(want) != len(from.AttributeTypes()) {
			return v, false
		}
		if sameType(from, t) {
			return v, true
		}
		attrs := v.AsValueMap()
		for name, t := range want {
			item, ok := attrs[name]
			if !ok {
				return v, false
			}
			if attrs[name], ok = element(item, t); !ok {
				return v, false
			}
		}
		return cty.ObjectVal(attrs), true
	}
	return v, sameType(from, t)
}

// sameType is Equals, but fast for the usual case that both types come from one
// schema. Their attributes are then the same map, not only equal ones.
func sameType(a, b cty.Type) bool {
	switch {
	case a.IsObjectType() && b.IsObjectType():
		x, y := a.AttributeTypes(), b.AttributeTypes()
		if len(x) != len(y) || len(a.OptionalAttributes()) != len(b.OptionalAttributes()) {
			return false
		}
		if len(x) > 0 && len(a.OptionalAttributes()) == 0 && reflect.ValueOf(x).Pointer() == reflect.ValueOf(y).Pointer() {
			return true
		}
	case a.IsListType() && b.IsListType(), a.IsSetType() && b.IsSetType(), a.IsMapType() && b.IsMapType():
		return sameType(a.ElementType(), b.ElementType())
	}
	return a.Equals(b)
}

func (f field) empty() cty.Value {
	if f.isBlock {
		switch f.mode {
		case "list":
			return cty.ListValEmpty(f.nested.ty)
		case "map":
			return cty.MapValEmpty(f.nested.ty)
		case "set":
			return cty.SetValEmpty(f.nested.ty)
		case "group":
			// An absent group has a structural default. Its child arguments
			// become mandatory only if the group itself was supplied.
			attrs := make(map[string]cty.Value, len(f.nested.fields))
			for name, child := range f.nested.fields {
				attrs[name] = child.empty()
			}
			return cty.ObjectVal(attrs)
		}
	}
	return cty.NullVal(f.ty)
}

func blockAttributes(v cty.Value) map[string]cty.Value {
	raw, marks := v.Unmark()
	attrs := raw.AsValueMap()
	if len(marks) > 0 {
		for k, child := range attrs {
			attrs[k] = child.WithMarks(marks)
		}
	}
	return attrs
}

func (b *block) normalizeObject(path string, v cty.Value, ds *diagnostics) cty.Value {
	attrs := blockAttributes(v)
	b.checkGroups(path+".", attrs, nil, nil, ds)
	return b.normalize(path+".", attrs, ds, true).WithSameMarks(v)
}

func (f field) coerce(path string, v cty.Value, ds *diagnostics) cty.Value {
	original := v
	if f.nested != nil {
		if !v.IsKnown() {
			if v.Type().IsPrimitiveType() {
				return mismatch(path, f.ty, original, ds)
			}
			if !f.allowZero && (f.min > 0 || f.max > 0) {
				ds.deferCheck(path)
			}
			return cty.UnknownVal(f.ty).WithSameMarks(v)
		}
		raw, marks := v.Unmark()
		if !raw.CanIterateElements() {
			return mismatch(path, f.ty, original, ds)
		}
		// Repeated block declarations arrive as tuples, including singletons.
		one := f.mode == "single" || f.mode == "group"
		mapping := v.Type().IsObjectType() || v.Type().IsMapType()
		if one && mapping {
			return f.nested.normalizeObject(path, v, ds)
		}
		if (f.mode == "map") != mapping {
			return mismatch(path, f.ty, original, ds)
		}
		var list []cty.Value
		keyed := map[string]cty.Value{}
		for it := raw.ElementIterator(); it.Next(); {
			k, x := it.Element()
			x = x.WithMarks(marks)
			var y cty.Value
			switch {
			case !x.IsKnown() && !x.Type().IsPrimitiveType():
				y = cty.UnknownVal(f.nested.ty).WithSameMarks(x)
				if f.nested.sensitive {
					y = y.Mark("sensitive")
				}
			case !x.IsNull() && (x.Type().IsObjectType() || x.Type().IsMapType()):
				y = f.nested.normalizeObject(path, x, ds)
			default:
				return mismatch(path, f.ty, original, ds)
			}
			if mapping {
				keyed[k.AsString()] = y
			} else {
				list = append(list, y)
			}
		}
		if one {
			if len(list) == 1 {
				return list[0]
			}
			if len(list) > 1 || f.min > 0 || f.required {
				f.badCount(path, len(list), !original.ContainsMarked(), ds)
			}
			return f.empty().WithMarks(marks)
		}
		if mapping {
			v = cty.ObjectVal(keyed)
		} else {
			v = cty.TupleVal(list)
		}
		v = v.WithMarks(marks)
	}
	result, err := convertValue(v, f.ty)
	if err != nil {
		return mismatch(path, f.ty, original, ds)
	}
	if f.min > 0 || f.max > 0 {
		raw, _ := result.Unmark()
		if !raw.Length().IsKnown() {
			if !f.allowZero {
				ds.deferCheck(path)
			}
		} else if count := uint64(raw.LengthInt()); (count < f.min && (count != 0 || !f.allowZero)) || (f.max != 0 && count > f.max) {
			f.badCount(path, int(count), !original.ContainsMarked(), ds)
		}
	}
	return result
}

func (f field) badCount(path string, count int, show bool, ds *diagnostics) {
	expected := fmt.Sprintf("at least %d blocks", f.min)
	switch {
	case f.mode == "single" || f.mode == "group":
		expected = "at most one block"
		if f.required || f.min > 0 {
			expected = "one block"
		}
	case f.max > 0:
		expected = fmt.Sprintf("between %d and %d blocks", f.min, f.max)
	}
	if f.allowZero {
		expected = "no blocks or " + expected
	}
	d := Details{Expected: expected}
	if show {
		d.Actual = Display(cty.NumberIntVal(int64(count)))
	}
	ds.fail("TFCK-V005", path, "Incorrect number of provider blocks.", d)
}

func mismatch(path string, ty cty.Type, v cty.Value, ds *diagnostics) cty.Value {
	// No value of some types converts, not even null. Terraform then rejects an unknown one as well.
	never := !v.Type().Equals(ty) && convert.GetConversionUnsafe(v.Type(), ty) == nil
	if configured, _ := presence(v); configured || never {
		actual := Display(v)
		if actual == "" && !v.IsMarked() {
			actual = TypeName(v.Type())
		}
		ds.fail("TFCK-V006", path, "Value cannot be converted to the provider's declared type.", Details{Expected: TypeName(ty), Actual: actual})
		(*ds)[len(*ds)-1].untyped = !configured
	}
	return cty.UnknownVal(ty).WithSameMarks(v)
}
