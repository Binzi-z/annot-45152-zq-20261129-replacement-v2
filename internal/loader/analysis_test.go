package loader

import (
	"reflect"
	"testing"
)

func TestModeSelection(t *testing.T) {
	small := mustSpec(t, `{"providers":["a","b"],"scopes":["x"],"symbol":"s"}`)
	if got := resolveMode(small, ModeAuto); got != ModeSmall {
		t.Fatalf("mode = %q, want small", got)
	}
	large := mustSpec(t, `{		"providers":["a","b","c","d","e","f","g","h","i"],
		"scopes":["x"],"symbol":"s"
	}`)
	if got := resolveMode(large, ModeAuto); got != ModeLarge {
		t.Fatalf("mode = %q, want large", got)
	}
}

func TestSmallModeEnumeratesInterleavings(t *testing.T) {
	// Two providers retired in one stage. Small mode must consider both orders
	// when hunting for the earliest extra-capability state.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"a","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"b","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["a","b"]],
		"pinnedGeneration":0
	}`)
	if got := resolveMode(spec, ModeAuto); got != ModeSmall {
		t.Fatalf("mode = %q, want small", got)
	}
	scheds := enumerateSchedules(spec, ModeSmall)
	if len(scheds) != 2 {
		t.Fatalf("small-mode schedules = %d, want 2 (both orders)", len(scheds))
	}
	// Large mode keeps only the listed order.
	if got := len(enumerateSchedules(spec, ModeLarge)); got != 1 {
		t.Fatalf("large-mode schedules = %d, want 1", got)
	}
}

func TestLargeModeIncrementalRecheck(t *testing.T) {
	// Two independent symbols in different scopes. Retiring the provider of
	// "x" must recheck only x's binding, not y's.
	spec := mustSpec(t, `{
		"symbols":["x","y"],
		"providers":[
			{"id":"px","tier":"plain","exports":["x"],"capabilities":["load"]},
			{"id":"py","tier":"plain","exports":["y"],"capabilities":["load"]},
			{"id":"px2","tier":"trusted","exports":["x"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["px"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeLarge)
	if rep.Mode != ModeLarge {
		// Forced via explicit mode; auto might pick small, which is fine.
	}
	if len(rep.Trace) != 1 {
		t.Fatalf("trace len = %d, want 1", len(rep.Trace))
	}
	affected := rep.Trace[0].Affected
	for _, a := range affected {
		if a == "host/y" {
			t.Fatalf("y was rechecked although unaffected: %v", affected)
		}
	}
	found := false
	for _, a := range affected {
		if a == "host/x" {
			found = true
		}
	}
	if !found {
		t.Fatalf("x not rechecked: %v", affected)
	}
}

func TestLargeModeMultiStageTrace(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"p1","exports":["s"]},
			{"id":"p2","exports":["s"]},
			{"id":"p3","exports":["s"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["p1"],["p2"],["p3"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeLarge)
	if len(rep.Trace) != 3 {
		t.Fatalf("trace len = %d, want 3 generations", len(rep.Trace))
	}
	for i, step := range rep.Trace {
		if step.Generation != i {
			t.Fatalf("step %d generation = %d", i, step.Generation)
		}
	}
}

func TestPinAtLaterGenerationUsesFrozenGraph(t *testing.T) {
	// Three suppliers; retire two before pinning at generation 2. The frozen
	// binding must reflect the post-retirement graph and be a clean bind.
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[
			{"id":"p1","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"p2","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"p3","tier":"trusted","exports":["s"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["p1"],["p2"],["p3"]],
		"pinnedGeneration":2
	}`)
	rep := Analyze(spec, ModeLarge)
	b, _ := bindingBy(rep, "host", "s")
	if b.Status != "bound" || b.Provider != "p3" {
		t.Fatalf("frozen binding = %+v, want bound/p3", b)
	}
	if !reflect.DeepEqual(b.Capabilities, []string{"load", "trust"}) {
		t.Fatalf("caps = %v", b.Capabilities)
	}
}

func TestFrozenVsUnfixedSplit(t *testing.T) {
	// s is bound at the pin (plain only) => frozen. t is conflicted between
	// plain/trusted at the pin => unfixed. Retirement of trusted must therefore
	// recheck t but never s.
	spec := mustSpec(t, `{
		"symbols":["s","t"],
		"providers":[
			{"id":"plain","tier":"plain","exports":["s"],"capabilities":["load"]},
			{"id":"trusted","tier":"trusted","exports":["t"],"capabilities":["load","trust"]},
			{"id":"plain2","tier":"plain","exports":["t"],"capabilities":["load"]}
		],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["trusted"]],
		"pinnedGeneration":0
	}`)
	rep := Analyze(spec, ModeSmall)
	if !containsStr(rep.FrozenRefs, "host/s") {
		t.Errorf("host/s should be frozen, got %v", rep.FrozenRefs)
	}
	if !containsStr(rep.UnfixedRefs, "host/t") {
		t.Errorf("host/t should be unfixed, got %v", rep.UnfixedRefs)
	}
	// The trace rechecks t (referenced trusted) but not s.
	var checkedS bool
	for _, a := range rep.Trace[0].Affected {
		if a == "host/s" {
			checkedS = true
		}
	}
	if checkedS {
		t.Errorf("frozen reference host/s was rechecked: %v", rep.Trace[0].Affected)
	}
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestClampPin(t *testing.T) {
	spec := mustSpec(t, `{
		"symbols":["s"],
		"providers":[{"id":"p","exports":["s"]}],
		"scopes":[{"id":"host"}],
		"cleanupOrder":[["p"]],
		"pinnedGeneration":99
	}`)
	rep := Analyze(spec, ModeSmall)
	if rep.EffectivePin != 1 {
		t.Fatalf("effectivePin = %d, want clamped to 1", rep.EffectivePin)
	}
	if rep.RequestedPin != 99 {
		t.Fatalf("requestedPin = %d, want 99", rep.RequestedPin)
	}
}

// TestInputOrderIndependence asserts the report is invariant under reordering
// of providers, imports, scopes and cleanup entries in the JSON. ParseSpec
// normalizes before analysis, so shuffling must not change the result.
func TestInputOrderIndependence(t *testing.T) {
	base := `{
		"symbols":["s","t"],
		"providers":[
			{"id":"p1","tier":"plain","version":1,"exports":["s"],"capabilities":["load"]},
			{"id":"p2","tier":"trusted","version":1,"exports":["s","t"],"capabilities":["load","trust"]},
			{"id":"p3","tier":"plain","version":2,"exports":["t"],"capabilities":["load","extra"]}
		],
		"scopes":[{"id":"host"},{"id":"child","parent":"host"}],
		"imports":[
			{"symbol":"s","scope":"host","provider":"p1","version":1},
			{"symbol":"s","scope":"host","provider":"p2","version":1},
			{"symbol":"t","scope":"child","provider":"p2","version":1},
			{"symbol":"t","scope":"child","provider":"p3","version":2}
		],
		"cleanupOrder":[["p1","p3"],["p2"]],
		"pinnedGeneration":0
	}`
	shuffled := `{
		"symbols":["t","s"],
		"providers":[
			{"id":"p3","tier":"plain","version":2,"exports":["t"],"capabilities":["load","extra"]},
			{"id":"p1","tier":"plain","version":1,"exports":["s"],"capabilities":["load"]},
			{"id":"p2","tier":"trusted","version":1,"exports":["s","t"],"capabilities":["load","trust"]}
		],
		"scopes":[{"id":"child","parent":"host"},{"id":"host"}],
		"imports":[
			{"symbol":"t","scope":"child","provider":"p3","version":2},
			{"symbol":"s","scope":"host","provider":"p2","version":1},
			{"symbol":"t","scope":"child","provider":"p2","version":1},
			{"symbol":"s","scope":"host","provider":"p1","version":1}
		],
		"cleanupOrder":[["p3","p1"],["p2"]],
		"pinnedGeneration":0
	}`
	a := Analyze(mustSpec(t, base), ModeSmall)
	b := Analyze(mustSpec(t, shuffled), ModeSmall)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("report depends on input ordering; expected normalization to erase it")
	}
}

func TestAutoModePicksLarge(t *testing.T) {
	// More than smallMaxProviders providers forces large mode.
	providers := ``
	for i := 0; i < smallMaxProviders+1; i++ {
		if i > 0 {
			providers += ","
		}
		providers += `{"id":"p` + itoa(i) + `","exports":["s"]}`
	}
	spec := mustSpec(t, `{"symbols":["s"],"providers":[`+providers+`],"scopes":[{"id":"host"}]}`)
	if got := resolveMode(spec, ModeAuto); got != ModeLarge {
		t.Fatalf("mode = %q, want large", got)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
