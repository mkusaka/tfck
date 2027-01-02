package source

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mkusaka/tfck/internal/testutil"
)

func TestProviderConfigurationSource(t *testing.T) {
	const sdk = `package p
import (
  sdk "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
  "github.com/hashicorp/terraform-plugin-sdk/v2/helper/validation"
  "time"
)
var settings = map[string]*sdk.Schema{
  "a": {Type: sdk.TypeString, Optional: true, ConflictsWith: []string{"b"}},
  "b": {Type: sdk.TypeString, Optional: true, ValidateFunc: validation.All(validation.StringLenBetween(1, 3), unknown)},
  "nested": {Type: sdk.TypeList, MaxItems: 1, Optional: true, Elem: &sdk.Resource{Schema: map[string]*sdk.Schema{
    "duration": {Type: sdk.TypeString, Optional: true, ValidateFunc: duration},
  }}},
}
func config() map[string]*sdk.Schema { return settings }
func makeProvider() *sdk.Provider { return &sdk.Provider{Schema: config()} }
func duration(v any, k string) (warnings []string, errors []error) {
  d, err := time.ParseDuration(v.(string))
  if err != nil { errors = append(errors, err); return }
  if d.Minutes() < 15 || d.Hours() > 12 { errors = append(errors, err) }
  return
}
`
	const framework = `package p
import (
  "context"
  "github.com/hashicorp/terraform-plugin-framework/provider"
  fws "github.com/hashicorp/terraform-plugin-framework/provider/schema"
  "github.com/hashicorp/terraform-plugin-framework/schema/validator"
  "github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
  "github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
)
type P struct{}
func (P) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {}
func (P) Schema(ctx context.Context, req provider.SchemaRequest, resp *provider.SchemaResponse) {
  resp.Schema = fws.Schema{
    Attributes: map[string]fws.Attribute{
      "a": fws.StringAttribute{Optional: true, Validators: []validator.String{stringvalidator.OneOf("yes", "no")}},
      "b": fws.StringAttribute{Optional: true},
    },
    Blocks: map[string]fws.Block{
      "nested": fws.ListNestedBlock{Validators: []validator.List{listvalidator.SizeAtMost(1)}, NestedObject: fws.NestedBlockObject{Attributes: map[string]fws.Attribute{
        "duration": fws.StringAttribute{Optional: true},
      }}},
    },
  }
}
`
	for _, tc := range []struct {
		name, sdk, framework string
		found                bool
		kinds                []string
		unread               []string
	}{
		{"sdk", sdk, "", true, []string{"conflicts_with", "format", "length_range"}, []string{"b"}},
		{"framework", "", framework, true, []string{"block_count", "enum"}, nil},
		{"mux", sdk, framework, true, []string{"block_count", "conflicts_with", "enum", "format", "length_range"}, []string{"b"}},
		{"plain map", strings.ReplaceAll(sdk, "&sdk.Provider{Schema: config()}", "config()"), "", false, nil, nil},
		{"resource schema", "", strings.ReplaceAll(framework, "provider.ConfigureRequest", "resource.ConfigureRequest"), false, nil, nil},
		{"different top-level", sdk, strings.ReplaceAll(framework, `"b":`, `"c":`), false, nil, nil},
		{"different type", sdk, strings.ReplaceAll(framework, `"b": fws.StringAttribute`, `"b": fws.BoolAttribute`), false, nil, nil},
		{"different nested", sdk, strings.ReplaceAll(framework, `"duration":`, `"length":`), false, nil, nil},
		{"mutated map", sdk + `func update() { delete(settings, "a") }`, "", false, nil, nil},
		{"opaque mux schema", sdk, strings.ReplaceAll(framework, "resp.Schema = fws.Schema{", "resp.Schema = other; _ = fws.Schema{"), false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"sdk.go": tc.sdk, "framework.go": tc.framework}
			got, _, err := Read(t.Context(), testutil.SourceArchive(t, files), map[string][]string{Configuration: {"nested", "a", "b"}}, nil)
			facts, present := got[Configuration]
			var kinds []string
			for path, limits := range facts.Limits {
				for _, c := range limits {
					kinds = append(kinds, c.Kind)
					if c.Pattern == "duration" && (path != "nested.duration" || c.Min != int64(15*time.Minute) || c.Max != int64(12*time.Hour)) {
						t.Errorf("duration on %s: %+v", path, c)
					}
				}
			}
			slices.Sort(kinds)
			if err != nil || present != tc.found || facts.Config != tc.found || !slices.Equal(kinds, tc.kinds) || !slices.Equal(facts.Unread, tc.unread) {
				t.Fatalf("got %+v, kinds %v, err %v", facts, kinds, err)
			}
		})
	}
}
