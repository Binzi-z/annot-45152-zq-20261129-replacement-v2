package loader

import (
	"reflect"
	"sort"
	"testing"
)

func bindingBy(rep *Report, scope, symbol string) (Binding, bool) {
	for _, b := range rep.Bindings {
		if b.Scope == scope && b.Symbol == symbol {
			return b, true
		}
	}
	return Binding{}, false
}

func TestPinnedBindingsImmuneToRetirement(t *testing.T) {
	// plain supplies s with [load]; trusted supplies s with [load trust].
	// The session pins generation 0; a later stage retires trusted. The frozen
	// bindings must still see both and the unpinned sweep must notice the loss.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"trusted","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["trusted"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeSmall)

	b, ok := bindingBy(rep, "host", "s")
	if !ok {
		t.Fatal("missing binding host/s")
	}
	if b.Status != "conflict" {
		t.Fatalf("pinned binding status = %q, want conflict", b.Status)
	}
	if !reflect.DeepEqual(b.Alternatives, []string{"plain", "trusted"}) {
		t.Fatalf("alternatives = %v", b.Alternatives)
	}
	if len(rep.Trace) != 1 {
		t.Fatalf("trace len = %d, want 1", len(rep.Trace))
	}
	step := rep.Trace[0]
	if !reflect.DeepEqual(step.Retired, []string{"trusted"}) {
		t.Fatalf("retired = %v", step.Retired)
	}
	if len(step.Changed) != 1 {
		t.Fatalf("changed = %v, want one delta", step.Changed)
	}
	d := step.Changed[0]
	if d.NewProvider != "plain" || d.NewStatus != "bound" {
		t.Fatalf("after retirement delta = %+v", d)
	}
}

func TestEarliestExtraCapability(t *testing.T) {
	// A name is ambiguous between plain [load] and trusted [load trust] at the
	// pin. Retiring plain leaves only trusted: an unpinned reference now proves
	// "trust", which it could not at freeze time. That is the earliest legal
	// state that grants extra capability.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"trusted","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["plain"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeSmall)
	if rep.EarliestExtra == nil {
		t.Fatal("earliestExtra = nil, want a state")
	}
	ee := rep.EarliestExtra
	if ee.Symbol != "s" || ee.Scope != "host" {
		t.Fatalf("earliest at %s/%s", ee.Scope, ee.Symbol)
	}
	if !reflect.DeepEqual(ee.Extra, []string{"trust"}) {
		t.Fatalf("extra = %v, want [trust]", ee.Extra)
	}
	if ee.Step != 1 || ee.Stage != 0 {
		t.Fatalf("earliest (step,stage) = (%d,%d), want (1,0)", ee.Step, ee.Stage)
	}
}

func TestNoExtraWithoutTarget(t *testing.T) {
	// Retiring the only supplier removes capability; nothing can be added.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]}],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["plain"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeSmall)
	if rep.EarliestExtra != nil {
		t.Fatalf("earliestExtra = %+v, want nil", rep.EarliestExtra)
	}
}

func TestUnprovenIntervalFromEquivalentProviders(t *testing.T) {
	// Two equivalent providers with identical capabilities: the capability is
	// proven but the supplier is unproven; no capability gap.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"a","tier":"trusted","exports":["s"],"capabilities":["load","trust"]},
			{"id":"b","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}]
	}`)
	rep := Analyze(spec, ModeSmall)
	b, _ := bindingBy(rep, "host", "s")
	if b.Status != "ambiguous" || !b.SupplierUnproven {
		t.Fatalf("binding = %+v, want ambiguous+supplierUnproven", b)
	}
	if len(b.UnprovenCapabilities) != 0 {
		t.Fatalf("unproven caps = %v, want none", b.UnprovenCapabilities)
	}
	if len(rep.LateBindingConflicts) != 0 {
		t.Fatalf("lateBindingConflicts = %v, want none", rep.LateBindingConflicts)
	}
}

func TestLateBindingConflictDifferentCaps(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"trusted","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}]
	}`)
	rep := Analyze(spec, ModeSmall)
	if len(rep.LateBindingConflicts) != 1 {
		t.Fatalf("lateBindingConflicts = %+v, want 1", rep.LateBindingConflicts)
	}
	c := rep.LateBindingConflicts[0]
	if c.Symbol != "s" {
		t.Fatalf("conflict symbol = %q", c.Symbol)
	}
	if !reflect.DeepEqual(c.Capabilities["plain"], []string{"load"}) ||
		!reflect.DeepEqual(c.Capabilities["trusted"], []string{"load", "trust"}) {
		t.Fatalf("capabilitiesByProvider = %v", c.Capabilities)
	}
	// The unproven interval marks "trust" as possible but not proven.
	if len(rep.UnprovenIntervals) != 1 {
		t.Fatalf("unprovenIntervals = %+v, want 1", rep.UnprovenIntervals)
	}
	if !reflect.DeepEqual(rep.UnprovenIntervals[0].UnprovenCapabilities, []string{"trust"}) {
		t.Fatalf("unproven = %v", rep.UnprovenIntervals[0].UnprovenCapabilities)
	}
}

func TestForwardResolutionAndCrossScopeCycle(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["probe"],
		"providers":[
			{"id":"hostlib","forwards":[{"symbol":"probe","to":"childlib","scope":"child"}]},
			{"id":"childlib","forwards":[{"symbol":"probe","to":"hostlib","scope":"host"}]}
		],
		"scopes":[{"id":"host"},{"id":"child","parent":"host"}]
	}`)
	rep := Analyze(spec, ModeSmall)
	b, _ := bindingBy(rep, "host", "probe")
	if b.Status != "cycle" {
		t.Fatalf("status = %q, want cycle", b.Status)
	}
	if !b.CrossScopeCycle {
		t.Fatal("crossScopeCycle = false, want true")
	}
	if len(rep.CrossScopeCycles) == 0 {
		t.Fatal("crossScopeCycles empty")
	}
}

func TestResolvedAcrossForwards(t *testing.T) {
	// trusted re-exports s from base; base has a body.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"base","tier":"plain","exports":["s"],"capabilities":["load","base"]},
			{"id":"trusted","tier":"trusted","forwards":{"s":"base"}}
		],
		"scopes":[{"id":"host"}],
		"imports":[{"symbol":"s","scope":"host","provider":"trusted","version":1}]
	}`)
	rep := Analyze(spec, ModeSmall)
	b, _ := bindingBy(rep, "host", "s")
	// Only trusted is a candidate start (via import), which forwards to base.
	if b.Status != "bound" || b.Provider != "base" {
		t.Fatalf("binding = %+v, want bound/base", b)
	}
	if !reflect.DeepEqual(b.Capabilities, []string{"base", "load"}) {
		t.Fatalf("caps = %v", b.Capabilities)
	}
}

func TestDeniedProviderCannotBeAliased(t *testing.T) {
	// host denies base. child forwards s to base. The child alias cannot
	// resurrect base: resolution from child is missing.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"base","exports":["s"]},
			{"id":"alias","forwards":{"s":"base"}}
		],
		"scopes":[{"id":"host","denied":["base"]},{"id":"child","parent":"host"}],
		"imports":[
			{"symbol":"s","scope":"child","provider":"alias","version":1}
		]
	}`)
	rep := Analyze(spec, ModeSmall)
	b, _ := bindingBy(rep, "child", "s")
	if b.Status != "missing" {
		t.Fatalf("child/s = %+v, want missing (denial inherited, alias ineffective)", b)
	}
}

func TestVersionedImportFilters(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"v1","version":1,"exports":["s"]},
			{"id":"v2","version":2,"exports":["s"]}
		],
		"scopes":[{"id":"host"}],
		"imports":[{"symbol":"s","scope":"host","provider":"v2","version":2}]
	}`)
	rep := Analyze(spec, ModeSmall)
	b, _ := bindingBy(rep, "host", "s")
	if b.Status != "bound" || b.Provider != "v2" {
		t.Fatalf("binding = %+v, want bound/v2", b)
	}
}

func TestDeterministicReport(t *testing.T) {
	raw := `{
		"symbols":["s"],
		"providers":[
			{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"trusted","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["plain"]],
		"imports":[{"symbol":"s","scope":"host","provider":"plain"},{"symbol":"s","scope":"host","provider":"trusted"}],
		"pinnedGeneration":0
	}`
	a := Analyze(mustSpec(t, raw), ModeSmall)
	b := Analyze(mustSpec(t, raw), ModeSmall)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("Analyze is not deterministic")
	}
}

func TestScopeSetSorted(t *testing.T) {
	spec := mustSpec(t, `{"providers":["a"],"scopes":["z","a","m"],"symbol":"s"}`)
	rep := Analyze(spec, ModeSmall)
	if !sort.StringsAreSorted(rep.Scopes) {
		t.Fatalf("scopes not sorted: %v", rep.Scopes)
	}
}
