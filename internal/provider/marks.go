package provider

import "github.com/zclconf/go-cty/cty"

// MarkSensitive applies schema annotations without losing existing value
// marks. A whole unknown container is marked if a child could be sensitive.
func (r *Registry) MarkSensitive(resource, attribute string, v cty.Value) cty.Value {
	b := r.schema(resource)
	if b == nil || !b.sensitive || v == cty.NilVal {
		return v
	}
	f := b.fields[attribute]
	if f.sensitive {
		return v.Mark("sensitive")
	}
	if f.nested == nil || !f.nested.sensitive {
		return v
	}
	out, _ := cty.Transform(v, func(path cty.Path, x cty.Value) (cty.Value, error) {
		current := f
		for _, step := range path {
			if current.nested == nil {
				return x, nil
			}
			switch s := step.(type) {
			case cty.GetAttrStep:
				if current.mode == "map" {
					current.mode = "single"
					continue
				}
				current = current.nested.fields[s.Name]
			case cty.IndexStep:
				// Input maps may represent a single nested object before conversion.
				if (current.mode == "single" || current.mode == "group") && s.Key.Type() == cty.String {
					current = current.nested.fields[s.Key.AsString()]
				} else {
					current.mode = "single"
				}
			}
		}
		if current.sensitive || (!x.IsKnown() && current.nested != nil && current.nested.sensitive) {
			return x.Mark("sensitive"), nil
		}
		return x, nil
	})
	return out
}
