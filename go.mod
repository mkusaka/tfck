module github.com/mkusaka/tfck

go 1.27.5

require (
	github.com/bmatcuk/doublestar/v4 v4.10.9
	github.com/hashicorp/go-hclog v1.6.3
	github.com/hashicorp/go-plugin v1.7.0
	github.com/hashicorp/hcl/v2 v2.24.0
	github.com/hashicorp/terraform-plugin-go v0.29.0
	github.com/magodo/terraform-client-go v0.0.0-20260323231236-1eeb783fd85e
	github.com/zclconf/go-cty v1.16.4
	github.com/zclconf/go-cty-yaml v1.2.0
	google.golang.org/grpc v1.79.3
)

replace github.com/hashicorp/terraform-json => github.com/magodo/terraform-json v0.13.1-0.20251203000701-180d3ccf4a28
