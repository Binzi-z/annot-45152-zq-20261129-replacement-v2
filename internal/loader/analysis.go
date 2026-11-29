package loader

import (
	"sort"
)

// Mode selects the analysis strategy.
const (
	ModeAuto  = "auto"
	ModeSmall = "small"
	ModeLarge = "large"
)

// smallLimits bound exhaustive enumeration so it stays tractable.
const (
	smallMaxProviders = 8
	smallMaxScopes    = 6
	smallMaxStage     = 5
	smallMaxPerms     = 5040 // product of per-stage factorials
)

// Report is the deterministic analysis output.
type Report struct {
	Mode    string   `json:"mode"`
	Scopes  []string `json:"scopes"`
	Symbols []string `json:"symbols"`
	// Generations is the number of cleanup stages; legal generations run
	// 0..Generations.
	Generations int `json:"generations"`
	// RequestedPin is the pinnedGeneration from input (or -1 if none) and
	// effectivePin is it clamped to [0, Generations].
	RequestedPin int  `json:"requestedPin"`
	EffectivePin int  `json:"effectivePin"`
	HasPin       bool `json:"hasPin"`

	// Bindings are the deterministic capability bindings of the pinned (frozen)
	// import graph. Retirement never perturbs them; the references that the
	// cleanup sweep may still disturb ("unfixed") are listed separately.
	Bindings []Binding `json:"bindings"`
	// FrozenRefs names the (scope/symbol) references fixed by the session; the
	// sweep never changes them.
	FrozenRefs []string `json:"frozenRefs"`
	// UnfixedRefs names the references retirement can still affect; these are
	// rechecked generation by generation in Trace.
	UnfixedRefs []string `json:"unfixedRefs"`

	// UnprovenIntervals lists capability residuals where equivalent providers
	// disagree, i.e. capabilities not certifiable from the pinned graph alone.
	UnprovenIntervals []UnprovenInterval `json:"unprovenIntervals"`

	// LateBindingConflicts lists bindings whose value depends on which deferred
	// supply is picked.
	LateBindingConflicts []Conflict `json:"lateBindingConflicts"`

	// CrossScopeCycles lists resolution cycles that leave their origin scope.
	CrossScopeCycles []CrossScopeCycle `json:"crossScopeCycles"`

	// EarliestExtra is the earliest legal post-pin state in which an unpinned
	// reference can obtain a capability it did not have at the pin.
	EarliestExtra *ExtraState `json:"earliestExtra,omitempty"`

	// Trace records the unpinned recheck. In large mode each entry is one
	// generation and lists only the bindings whose generation advanced.
	Trace []GenerationStep `json:"trace,omitempty"`
}

// UnprovenInterval is the "未证区间": the capability gap caused by multiple
// equivalent providers furnishing the same name.
type UnprovenInterval struct {
	Scope                string   `json:"scope"`
	Symbol               string   `json:"symbol"`
	Providers            []string `json:"providers"`
	ProvenCapabilities   []string `json:"provenCapabilities"`
	UnprovenCapabilities []string `json:"unprovenCapabilities"`
}

// Conflict marks a late-binding conflict.
type Conflict struct {
	Scope        string              `json:"scope"`
	Symbol       string              `json:"symbol"`
	Providers    []string            `json:"providers"`
	Capabilities map[string][]string `json:"capabilitiesByProvider,omitempty"`
}

// CrossScopeCycle marks a cycle that crosses a scope boundary.
type CrossScopeCycle struct {
	Scope  string   `json:"scope"`
	Symbol string   `json:"symbol"`
	Path   []string `json:"path"`
}

// ExtraState is the earliest legal state yielding extra capability.
type ExtraState struct {
	// Step is the 1-based number of retirement events applied to reach the
	// state along the witnessing interleaving.
	Step         int      `json:"step"`
	Stage        int      `json:"stage"`
	Symbol       string   `json:"symbol"`
	Scope        string   `json:"scope"`
	Retired      []string `json:"retired"`
	Baseline     []string `json:"baselineCapabilities"`
	Extra        []string `json:"extraCapabilities"`
	Interleaving []string `json:"interleaving"`
}

// GenerationStep records one recheck generation.
type GenerationStep struct {
	Generation int      `json:"generation"`
	Retired    []string `json:"retired"`
	// Affected lists (scope/symbol) keys whose binding was rechecked.
	Affected []string `json:"affected"`
	// Changed lists keys whose capability binding generation advanced.
	Changed []BindingDelta `json:"changed,omitempty"`
}

// BindingDelta records a binding whose value changed at a generation.
type BindingDelta struct {
	Scope       string   `json:"scope"`
	Symbol      string   `json:"symbol"`
	OldStatus   string   `json:"oldStatus"`
	NewStatus   string   `json:"newStatus"`
	OldProvider string   `json:"oldProvider,omitempty"`
	NewProvider string   `json:"newProvider,omitempty"`
	OldCaps     []string `json:"oldCapabilities,omitempty"`
	NewCaps     []string `json:"newCapabilities,omitempty"`
}

// Analyze runs the full read-only analysis.
func Analyze(spec *Spec, mode string) *Report {
	mode = resolveMode(spec, mode)
	rep := &Report{Mode: mode, Generations: maxGeneration(spec)}
	for _, sc := range spec.Scopes {
		rep.Scopes = append(rep.Scopes, sc.ID)
	}
	rep.Symbols = append(rep.Symbols, spec.Symbols...)
	sort.Strings(rep.Scopes)
	sort.Strings(rep.Symbols)

	rep.RequestedPin = -1
	if spec.HasPin {
		rep.HasPin = true
		rep.RequestedPin = spec.Pinned
		rep.EffectivePin = clamp(spec.Pinned, 0, maxGeneration(spec))
	} else {
		rep.EffectivePin = 0
	}

	// Pinned (frozen) bindings: the graph as the opened session fixed it at the
	// pin generation. Retirement at or after the pin never perturbs these.
	frozen := genEnv(spec, rep.EffectivePin)
	keys := frozen.keys()
	rep.Bindings = make([]Binding, 0, len(keys))
	bindingOf := make(map[bindingKey]Binding, len(keys))
	for _, k := range keys {
		b := frozen.computeBinding(k)
		rep.Bindings = append(rep.Bindings, b)
		bindingOf[k] = b
	}

	// Split references by pinning. A reference bound at the pin is fixed: the
	// opened session holds its supplier, so retirement cannot disturb it
	// ("供应者退役只影响未固定的引用"). Everything else is unfixed and rechecked
	// by the cleanup sweep, which is where extra capability can surface.
	var unfixed []bindingKey
	for _, k := range keys {
		if bindingOf[k].Status == "bound" {
			rep.FrozenRefs = append(rep.FrozenRefs, keyString(k))
		} else {
			rep.UnfixedRefs = append(rep.UnfixedRefs, keyString(k))
			unfixed = append(unfixed, k)
		}
	}

	// Derived views over the pinned bindings.
	for _, b := range rep.Bindings {
		if b.LateBindingConflict {
			rep.LateBindingConflicts = append(rep.LateBindingConflicts, buildConflict(b))
		}
		if len(b.UnprovenCapabilities) > 0 {
			rep.UnprovenIntervals = append(rep.UnprovenIntervals, UnprovenInterval{
				Scope:                b.Scope,
				Symbol:               b.Symbol,
				Providers:            b.Alternatives,
				ProvenCapabilities:   b.ProvenCapabilities,
				UnprovenCapabilities: b.UnprovenCapabilities,
			})
		}
		if b.CrossScopeCycle {
			rep.CrossScopeCycles = append(rep.CrossScopeCycles, buildCycle(b))
		}
	}

	// Unpinned sweep: retirement only affects the unfixed references.
	rep.Trace, rep.EarliestExtra = sweep(spec, unfixed, rep.EffectivePin, mode)
	return rep
}

func buildConflict(b Binding) Conflict {
	c := Conflict{Scope: b.Scope, Symbol: b.Symbol, Providers: append([]string(nil), b.Alternatives...)}
	c.Capabilities = map[string][]string{}
	for _, ch := range b.Choices {
		if ch.Outcome == OutcomeResolved && len(ch.Caps) > 0 {
			c.Capabilities[ch.Final] = ch.Caps
		}
	}
	if len(c.Capabilities) == 0 {
		c.Capabilities = nil
	}
	return c
}

func buildCycle(b Binding) CrossScopeCycle {
	c := CrossScopeCycle{Scope: b.Scope, Symbol: b.Symbol}
	for _, ch := range b.Choices {
		if ch.Outcome == OutcomeCycle && ch.CrossScope {
			c.Path = append([]string(nil), ch.Path...)
			break
		}
	}
	return c
}

func resolveMode(spec *Spec, mode string) string {
	switch mode {
	case ModeSmall:
		return ModeSmall
	case ModeLarge:
		return ModeLarge
	}
	if len(spec.Providers) > smallMaxProviders || len(spec.Scopes) > smallMaxScopes {
		return ModeLarge
	}
	perm := 1
	for _, st := range spec.Cleanup {
		if len(st) > smallMaxStage {
			return ModeLarge
		}
		perm *= factorial(len(st))
		if perm > smallMaxPerms {
			return ModeLarge
		}
	}
	return ModeSmall
}

func factorial(n int) int {
	r := 1
	for i := 2; i <= n; i++ {
		r *= i
	}
	return r
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// sweep explores post-pin retirement states. Small mode enumerates every
// intra-stage interleaving and reports the earliest legal state (fewest
// retirement events applied after the pin) that grants an unpinned reference an
// extra proven capability. Large mode walks the listed order once and reports
// the per-generation incremental recheck of affected bindings.
func sweep(spec *Spec, keys []bindingKey, pin int, mode string) ([]GenerationStep, *ExtraState) {
	sess := newSweepSession(spec, keys, pin)

	// Trace: the canonical (listed-order) schedule, stage by stage.
	trace, _ := sess.simulate(canonicalSchedule(spec))

	var best *ExtraState
	for _, sched := range enumerateSchedules(spec, mode) {
		_, earliest := sess.simulate(sched)
		if earlierExtra(earliest, best) {
			best = earliest
		}
	}
	return trace, best
}

// sweepSession holds the frozen baseline so every interleaving is compared
// against the same pinned capability set. "Extra" means an unfixed reference
// proves capability the frozen import graph did not.
type sweepSession struct {
	spec *Spec
	keys []bindingKey
	pin  int
	base map[bindingKey]Binding
}

func newSweepSession(spec *Spec, keys []bindingKey, pin int) *sweepSession {
	frozen := genEnv(spec, pin)
	base := make(map[bindingKey]Binding, len(keys))
	for _, k := range keys {
		base[k] = frozen.computeBinding(k)
	}
	return &sweepSession{spec: spec, keys: keys, pin: pin, base: base}
}

// simulate applies one interleaving. Generations before the pin already shaped
// the frozen graph; only stages at or after the pin disturb unfixed references.
// Only keys whose evidence references a freshly-retired provider are rechecked
// (incremental by affected binding). It returns the per-stage trace and the
// earliest extra-capability state reached along this interleaving.
func (s *sweepSession) simulate(sched []retireEvent) ([]GenerationStep, *ExtraState) {
	dead := retiredBy(s.spec, s.pin)
	env := newEnv(s.spec, func(id string) bool { return !dead[id] })
	prev := make(map[bindingKey]Binding, len(s.keys))
	for _, k := range s.keys {
		prev[k] = env.computeBinding(k)
	}

	step := 0
	var interleaving []string
	var trace []GenerationStep
	var earliest *ExtraState

	i := 0
	for i < len(sched) {
		stage := sched[i].Stage
		j := i
		for j < len(sched) && sched[j].Stage == stage {
			j++
		}
		if stage < s.pin {
			i = j // already reflected in the frozen graph
			continue
		}

		stageStart := cloneBindings(prev)
		var retired []string
		var affectedOrder []string
		affectedSet := map[bindingKey]bool{}

		for _, ev := range sched[i:j] {
			dead[ev.Provider] = true
			step++
			interleaving = append(interleaving, ev.Provider)
			retired = append(retired, ev.Provider)

			for _, k := range affectedBy(prev, ev.Provider) {
				affectedSet[k] = true
				affectedOrder = append(affectedOrder, keyString(k))
				cur := env.computeBinding(k)
				if earliest == nil {
					if extra := extraCapabilities(s.base[k], cur); len(extra) > 0 {
						earliest = &ExtraState{
							Step: step, Stage: stage, Scope: k.Scope, Symbol: k.Symbol,
							Retired:      append([]string(nil), interleaving...),
							Baseline:     append([]string(nil), provenOf(s.base[k])...),
							Extra:        extra,
							Interleaving: append([]string(nil), interleaving...),
						}
					}
				}
				prev[k] = cur
			}
		}

		sortedAffected := sortKeys(affectedSet)
		var changed []BindingDelta
		for _, k := range sortedAffected {
			if bindingChanged(stageStart[k], prev[k]) {
				changed = append(changed, delta(k, stageStart[k], prev[k]))
			}
		}
		trace = append(trace, GenerationStep{
			Generation: stage,
			Retired:    retired,
			Affected:   dedupePreserve(affectedOrder),
			Changed:    changed,
		})
		i = j
	}
	return trace, earliest
}

func earlierExtra(a, b *ExtraState) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	if a.Step != b.Step {
		return a.Step < b.Step
	}
	return join(a.Interleaving) < join(b.Interleaving)
}

func cloneBindings(in map[bindingKey]Binding) map[bindingKey]Binding {
	out := make(map[bindingKey]Binding, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func sortKeys(m map[bindingKey]bool) []bindingKey {
	out := make([]bindingKey, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Symbol != out[b].Symbol {
			return out[a].Symbol < out[b].Symbol
		}
		return out[a].Scope < out[b].Scope
	})
	return out
}

// affectedBy returns keys whose current binding's evidence referenced p.
func affectedBy(prev map[bindingKey]Binding, p string) []bindingKey {
	var out []bindingKey
	for k, b := range prev {
		if bindingReferences(b, p) {
			out = append(out, k)
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Symbol != out[b].Symbol {
			return out[a].Symbol < out[b].Symbol
		}
		return out[a].Scope < out[b].Scope
	})
	return out
}

func bindingReferences(b Binding, p string) bool {
	if b.Provider == p {
		return true
	}
	for _, alt := range b.Alternatives {
		if alt == p {
			return true
		}
	}
	for _, ch := range b.Choices {
		if ch.Start == p || ch.Final == p {
			return true
		}
		for _, hop := range ch.Path {
			if providerFromHop(hop) == p {
				return true
			}
		}
	}
	return false
}

func bindingChanged(a, b Binding) bool {
	if a.Status != b.Status || a.Provider != b.Provider {
		return true
	}
	return !capsEqual(a.ProvenCapabilities, b.ProvenCapabilities) ||
		!capsEqual(a.UnprovenCapabilities, b.UnprovenCapabilities) ||
		!capsEqual(a.PossibleCapabilities, b.PossibleCapabilities)
}

// extraCapabilities returns capabilities now proven that were not proven in the
// pinned baseline. A previously-missing binding that resolves counts as extra.
func extraCapabilities(base, cur Binding) []string {
	nowProven := cur.ProvenCapabilities
	if cur.Status == "bound" {
		nowProven = cur.Capabilities
	}
	return setDiff(nowProven, base.ProvenCapabilities)
}

func delta(k bindingKey, old, cur Binding) BindingDelta {
	return BindingDelta{
		Scope: k.Scope, Symbol: k.Symbol,
		OldStatus: old.Status, NewStatus: cur.Status,
		OldProvider: old.Provider, NewProvider: cur.Provider,
		OldCaps: append([]string(nil), provenOf(old)...),
		NewCaps: append([]string(nil), provenOf(cur)...),
	}
}

func provenOf(b Binding) []string {
	if b.Status == "bound" {
		return b.Capabilities
	}
	return b.ProvenCapabilities
}

func keyString(k bindingKey) string { return k.Scope + "/" + k.Symbol }

func join(in []string) string {
	out := ""
	for i, s := range in {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func dedupePreserve(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// retireEvent is one provider retirement within a stage.
type retireEvent struct {
	Stage    int
	Provider string
}

// canonicalSchedule is the stated cleanup order: one event per provider, stage
// by stage, providers in listed order.
func canonicalSchedule(spec *Spec) []retireEvent {
	var out []retireEvent
	for i, st := range spec.Cleanup {
		for _, p := range st {
			out = append(out, retireEvent{Stage: i, Provider: p})
		}
	}
	return out
}

// enumerateSchedules produces the schedules to explore. Stages run in order;
// within a stage, small mode tries every permutation (all interleavings) and
// large mode uses the listed order (incremental recheck).
func enumerateSchedules(spec *Spec, mode string) [][]retireEvent {
	perStage := make([][][]retireEvent, len(spec.Cleanup))
	for i, st := range spec.Cleanup {
		if mode == ModeSmall {
			for _, perm := range permutations(st) {
				var evs []retireEvent
				for _, p := range perm {
					evs = append(evs, retireEvent{Stage: i, Provider: p})
				}
				perStage[i] = append(perStage[i], evs)
			}
		} else {
			var evs []retireEvent
			for _, p := range st {
				evs = append(evs, retireEvent{Stage: i, Provider: p})
			}
			perStage[i] = append(perStage[i], evs)
		}
	}
	if len(perStage) == 0 {
		return [][]retireEvent{{}}
	}
	// Cartesian product across stages: each stage contributes one of its
	// orderings, and stage order is fixed.
	schedules := [][]retireEvent{{}}
	for _, evs := range perStage {
		var next [][]retireEvent
		for _, prefix := range schedules {
			for _, stageEvents := range evs {
				joined := append(append([]retireEvent(nil), prefix...), stageEvents...)
				next = append(next, joined)
			}
		}
		schedules = next
	}
	if len(schedules) == 0 {
		return [][]retireEvent{{}}
	}
	return schedules
}

func permutations(in []string) [][]string {
	if len(in) == 0 {
		return [][]string{{}}
	}
	var out [][]string
	used := make([]bool, len(in))
	var cur []string
	var rec func()
	rec = func() {
		if len(cur) == len(in) {
			out = append(out, append([]string(nil), cur...))
			return
		}
		for i := range in {
			if used[i] {
				continue
			}
			used[i] = true
			cur = append(cur, in[i])
			rec()
			cur = cur[:len(cur)-1]
			used[i] = false
		}
	}
	rec()
	sort.SliceStable(out, func(a, b int) bool { return join(out[a]) < join(out[b]) })
	return out
}
