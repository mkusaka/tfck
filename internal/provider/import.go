package provider

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	v5 "github.com/hashicorp/terraform-plugin-go/tfprotov5"
	v6 "github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/zclconf/go-cty/cty"
)

// importer asks a provider to parse import IDs. The provider has no
// configuration and therefore no credentials, so many importers crash once
// they need a client. They run in a process of their own, apart from
// configuration validation.
type importer struct {
	mu   sync.Mutex
	ctx  context.Context
	path string
	conn *connection
	seen map[string]*Diagnostic
}

// needsConfiguration matches complaints about the missing configuration
// rather than about the ID.
var needsConfiguration = regexp.MustCompile(`(?i)\bconfigur|\bcredential|\bclient\b|\bauthenticat`)

// CheckImportID returns nil if the provider accepts the ID or none can be asked.
func (r *Registry) CheckImportID(ctx context.Context, resource, id string) *Diagnostic {
	b := r.schema(resource)
	if b == nil || b.importer == nil || ctx.Err() != nil {
		return nil
	}
	_, name := resourceParts(resource)
	return b.importer.check(ctx, name, id)
}

func (i *importer) check(ctx context.Context, name, id string) *Diagnostic {
	i.mu.Lock()
	defer i.mu.Unlock()
	key := name + "\x00" + id
	if d, ok := i.seen[key]; ok {
		return d
	}
	incomplete := &Diagnostic{Code: "TFCK_SCOPE", Severity: "deferred", Message: "The provider cannot check this import ID without its configuration."}
	if i.conn == nil {
		conn, stop, err := launch(i.ctx, i.path)
		if err != nil {
			return incomplete
		}
		stop()
		i.conn = conn
	}
	message, rejected, err := i.conn.importState(ctx, name, id)
	if ctx.Err() != nil {
		return incomplete // Canceled, not answered.
	}
	var d *Diagnostic
	switch {
	case err != nil:
		i.conn.close()
		i.conn, d = nil, incomplete
	case rejected && needsConfiguration.MatchString(strings.ReplaceAll(message, id, "")):
		d = incomplete
	case rejected:
		d = &Diagnostic{Code: "TFCK_IMPORT", Severity: "error", Message: "The provider rejects this import ID.", Details: Details{Actual: Display(cty.StringVal(id)), ProviderMessage: message}}
	}
	if i.seen == nil {
		i.seen = map[string]*Diagnostic{}
	}
	i.seen[key] = d
	return d
}

func (i *importer) close() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.conn != nil {
		i.conn.close()
		i.conn = nil
	}
}

func (c *connection) importState(ctx context.Context, name, id string) (message string, rejected bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// IDs often look like paths, so the text keeps them. It can only quote the
	// ID, which the report shows as well.
	text := func(summary, detail string) string {
		return boundedProviderText(strings.TrimSpace(printable(summary) + " " + printable(detail)))
	}
	if p := c.raw.AsV5Client(); p != nil {
		res, err := p.ImportResourceState(ctx, &v5.ImportResourceStateRequest{TypeName: name, ID: id})
		if err != nil || res == nil {
			return "", false, errAttach
		}
		for _, d := range res.Diagnostics {
			if d != nil && d.Severity == v5.DiagnosticSeverityError {
				return text(d.Summary, d.Detail), true, nil
			}
		}
		return "", false, nil
	}
	res, err := c.raw.AsV6Client().ImportResourceState(ctx, &v6.ImportResourceStateRequest{TypeName: name, ID: id})
	if err != nil || res == nil {
		return "", false, errAttach
	}
	for _, d := range res.Diagnostics {
		if d != nil && d.Severity == v6.DiagnosticSeverityError {
			return text(d.Summary, d.Detail), true, nil
		}
	}
	return "", false, nil
}
