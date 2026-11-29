package loader

import (
	"os"
	"reflect"
	"testing"
)

func mustSpec(t *testing.T, raw string) *Spec {
	t.Helper()
	spec, err := ParseSpec([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	return spec
}

func TestParseShippedFixture(t *testing.T) {
	raw, err := os.ReadFile("../../fixture.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	spec, err := ParseSpec(raw)
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	if got := len(spec.Providers); got != 2 {
		t.Fatalf("providers = %d, want 2", got)
	}
	if got := len(spec.Scopes); got != 2 {
		t.Fatalf("scopes = %d, want 2", got)
	}
	if got := spec.Symbols; !reflect.DeepEqual(got, []string{"audit"}) {
		t.Fatalf("symbols = %v, want [audit]", got)
	}
	if !spec.HasPin || spec.Pinned != 3 {
		t.Fatalf("pin = (%v,%d), want (true,3)", spec.HasPin, spec.Pinned)
	}
	// plain and trusted both forward audit to each other => a re-export cycle.
	for _, id := range []string{"plain", "trusted"} {
		p := spec.Providers[findProvider(spec.Providers, id)]
		if len(p.Forwards) != 1 {
			t.Fatalf("%s forwards = %v, want 1", id, p.Forwards)
		}
	}
}

func TestParseRejectsBadInput(t *testing.T) {
	cases := []string{
		`not json`,
		`{"redirects": [[0, 5]]}`,
		`{"providers": ["a"], "imports": [{"symbol": "s", "scope": "q"}]}`,
		`{"cleanupOrder": 3}`,
	}
	for _, c := range cases {
		if _, err := ParseSpec([]byte(c)); err == nil {
			t.Errorf("ParseSpec(%q) = nil error, want error", c)
		}
	}
}

func TestParseScopesAndDenial(t *testing.T) {
	spec := mustSpec(t, `{
		"providers": ["plain","trusted"],
		"scopes": [
			{"id":"host"},
			{"id":"child","parent":"host","denied":["trusted"]},
			{"id":"sandbox","parent":"child"}
		],
		"symbol":"s"
	}`)
	e := allLiveEnv(spec)
	// Denial is inherited: child denies, sandbox inherits, host does not.
	if !e.deniedIn("trusted", "child") {
		t.Error("child should deny trusted")
	}
	if !e.deniedIn("trusted", "sandbox") {
		t.Error("sandbox should inherit child's denial")
	}
	if e.deniedIn("trusted", "host") {
		t.Error("host should not deny trusted")
	}
}

func TestParseScopeCapabilityOverride(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["op"],
		"providers":[
			{"id":"p","tier":"plain","exports":["op"],"capabilities":["load"],
			 "scopeCapabilities":{"admin":["load","elevated"]}}
		],
		"scopes":[{"id":"user"},{"id":"admin","parent":"user"}]
	}`)
	e := allLiveEnv(spec)
	if got := e.capabilities("p", "user"); !reflect.DeepEqual(got, []string{"load"}) {
		t.Errorf("user caps = %v, want [load]", got)
	}
	if got := e.capabilities("p", "admin"); !reflect.DeepEqual(got, []string{"elevated", "load"}) {
		t.Errorf("admin caps = %v, want [elevated load]", got)
	}
}

func TestNormalizeDeterministic(t *testing.T) {
	raw := `{"providers":["trusted","plain"],"scopes":["host","child"],
		"symbol":"audit","redirects":[[1,0],[0,1]]}`
	a := mustSpec(t, raw)
	b := mustSpec(t, raw)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("ParseSpec is not deterministic")
	}
	// Providers sort by ID regardless of input order.
	if a.Providers[0].ID != "plain" || a.Providers[1].ID != "trusted" {
		t.Fatalf("providers not sorted: %v %v", a.Providers[0].ID, a.Providers[1].ID)
	}
}

func TestParseTopLevelForwards(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":["a","b"],
		"scopes":["host"],
		"forwards":{"a":{"s":"b"}}
	}`)
	a := spec.Providers[findProvider(spec.Providers, "a")]
	if len(a.Forwards) != 1 || a.Forwards[0].Target != "b" {
		t.Fatalf("a forwards = %+v, want one forward to b", a.Forwards)
	}
}

func TestParseFlatCleanupOrder(t *testing.T) {
	spec := mustSpec(t, `{
		"providers":["a","b"],"scopes":["host"],"symbol":"s",
		"cleanupOrder":["a","b"]
	}`)
	if len(spec.Cleanup) != 2 {
		t.Fatalf("cleanup stages = %d, want 2 (one per entry)", len(spec.Cleanup))
	}
	if spec.Cleanup[0][0] != "a" || spec.Cleanup[1][0] != "b" {
		t.Fatalf("cleanup = %v", spec.Cleanup)
	}
}

func TestParseStringScopesInferRoot(t *testing.T) {
	spec := mustSpec(t, `{"providers":["a"],"scopes":["root","leaf1","leaf2"],"symbol":"s"}`)
	e := allLiveEnv(spec)
	for _, id := range []string{"leaf1", "leaf2"} {
		if e.parents[id] != "root" {
			t.Errorf("scope %q parent = %q, want root", id, e.parents[id])
		}
	}
	if e.parents["root"] != "" {
		t.Errorf("root parent = %q, want empty", e.parents["root"])
	}
}

func TestParseForwardObjectForms(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s","t"],
		"providers":[
			{"id":"a","forwards":{"s":["b","c"],"t":{"to":"b","scope":"host"}}},
			{"id":"b","exports":["s","t"]},
			{"id":"c","exports":["s","t"]}
		],
		"scopes":[{"id":"host"}]
	}`)
	a := spec.Providers[findProvider(spec.Providers, "a")]
	if len(a.Forwards) != 3 {
		t.Fatalf("a forwards = %d, want 3", len(a.Forwards))
	}
	var scoped *Forward
	for i := range a.Forwards {
		if a.Forwards[i].Symbol == "t" {
			scoped = &a.Forwards[i]
		}
	}
	if scoped == nil || scoped.Scope != "host" {
		t.Fatalf("scoped forward = %+v", scoped)
	}
}
