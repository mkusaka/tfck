package analysis

import (
	"strings"
	"testing"
	"time"
)

func TestCosts(t *testing.T) {
	c := &Costs{}
	_, err := Analyze(t.Context(), Options{Root: t.TempDir(), Disk: &Disk{Costs: c}, Files: map[string][]byte{
		"main.tf": []byte(`module "a" {
  source = "./names"
  text   = "a"
}
module "b" {
  source = "./names"
  text   = "b"
}
output "all" {
  value = [module.a.long, module.b.long]
}
`),
		"names/main.tf": []byte("variable \"text\" {\n  type = string\n}\nlocals {\n  long = upper(var.text)\n}\noutput \"long\" {\n  value = local.long\n}\n"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if x := c.by["names/main.tf:5 local.long"]; x == nil || x.times != 2 || x.own <= 0 {
		t.Fatalf("local.long: %+v in %v", x, c.by)
	}
	c = &Costs{by: map[string]*cost{
		"fast": {name: "fast", times: 9, own: time.Millisecond},
		"slow": {name: "slow", times: 3, own: 3 * time.Millisecond},
		"none": {name: "none", times: 1},
	}}
	var b strings.Builder
	c.Print(&b, 2)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || strings.Join(strings.Fields(lines[1]), " ") != "3ms 75.0% 3 1ms slow" || !strings.HasSuffix(lines[2], "fast") {
		t.Errorf("got %q", b.String())
	}
}

// The time of a declaration excludes that of the ones it needs.
func TestOwnCost(t *testing.T) {
	c := &Costs{}
	m := &module{session: &session{Options: Options{Disk: &Disk{Costs: c}}}}
	outer := m.measure("local.outer", &decl{})
	inner := m.measure("local.inner", &decl{})
	time.Sleep(20 * time.Millisecond)
	inner()
	outer()
	for name, x := range c.by {
		if slow := x.own >= 20*time.Millisecond; slow != strings.HasSuffix(name, "inner") {
			t.Errorf("%s: %s", name, x.own)
		}
	}
	if m.inner < 20*time.Millisecond {
		t.Errorf("total %s", m.inner)
	}
}
