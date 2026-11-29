package loader

import (
	"sort"
)

// Outcome classifies a deterministic resolution walk.
type Outcome string

const (
	// OutcomeResolved: the walk reached a provider that furnishes the symbol
	// locally (a body), and every forward hop had a unique live target.
	OutcomeResolved Outcome = "resolved"
	// OutcomeAmbiguous: a forward offered two or more distinct live
	// (scope, target) successors; the deferred supply is genuinely ambiguous.
	OutcomeAmbiguous Outcome = "ambiguous"
	// OutcomeCycle: the walk revisited a (scope, provider) state it was
	// already in before reaching a body.
	OutcomeCycle Outcome = "cycle"
	// OutcomeMissing: no eligible start, or the walk dead-ended with no export
	// and no live forward.
	OutcomeMissing Outcome = "missing"
)

// Choice is one auditable resolution attempt: a start provider and the
// deterministic outcome reached from it (or a fan-out marker).
type Choice struct {
	Start        string   `json:"start"`
	Outcome      Outcome  `json:"outcome"`
	Final        string   `json:"final,omitempty"`
	Caps         []string `json:"capabilities,omitempty"`
	Path         []string `json:"path,omitempty"`
	CrossScope   bool     `json:"crossScope,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"`
}

// det is one deterministic terminal outcome of a walk.
type det struct {
	kind       Outcome
	final      string
	scope      string
	path       []string
	crossScope bool
}

// walkState is a frontier position.
type walkState struct {
	scope string
	prov  string
	path  []string
	seen  map[state]bool
}

// enumerateStarts resolves symbol s from scope q starting at every candidate,
// expanding fan-outs into all deterministic branches. It returns terminal
// outcomes plus the fan-out provider sets observed (for ambiguity reporting).
func (e *env) enumerateStarts(q, s string) ([]det, [][]string, bool) {
	starts := e.candidateStarts(q, s)
	var outs []det
	var fanouts [][]string
	sawStart := false
	for _, st := range starts {
		sawStart = true
		o, f := e.walk(q, s, st)
		outs = append(outs, o...)
		fanouts = append(fanouts, f...)
	}
	return outs, fanouts, sawStart && len(starts) > 0
}

// walk explores from a single start, following unique forwards and branching
// at fan-outs. Cycles are cut by (scope, provider) revisit.
func (e *env) walk(q, s, start string) ([]det, [][]string) {
	var outs []det
	var fanouts [][]string

	origin := state{Scope: q, Prov: start}
	if !e.eligible(start, q) {
		out := det{kind: OutcomeMissing, path: []string{q + "/" + start}}
		return []det{out}, nil
	}
	stack := []walkState{{
		scope: q, prov: start,
		path: []string{q + "/" + start},
		seen: map[state]bool{origin: true},
	}}

	for len(stack) > 0 {
		ws := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		// Local body wins over any forward: this is where the symbol is defined.
		if e.exports(ws.prov, s) {
			outs = append(outs, det{
				kind: OutcomeResolved, final: ws.prov, scope: ws.scope,
				path: ws.path, crossScope: crossesScope(ws.path),
			})
			continue
		}

		next := e.liveSuccessors(ws.scope, ws.prov, s)
		switch len(next) {
		case 0:
			outs = append(outs, det{
				kind: OutcomeMissing, path: ws.path,
				crossScope: crossesScope(ws.path),
			})
		case 1:
			n := next[0]
			st := state{Scope: n.scope, Prov: n.prov}
			if ws.seen[st] {
				p := append(append([]string(nil), ws.path...), n.scope+"/"+n.prov)
				outs = append(outs, det{kind: OutcomeCycle, path: p, crossScope: crossesScope(p)})
				continue
			}
			seen := cloneSeen(ws.seen)
			seen[st] = true
			stack = append(stack, walkState{
				scope: n.scope, prov: n.prov,
				path: append(append([]string(nil), ws.path...), n.scope+"/"+n.prov),
				seen: seen,
			})
		default:
			// Fan-out: record the ambiguous alternatives, then branch.
			var alts []string
			for _, n := range next {
				alts = append(alts, n.prov)
			}
			fanouts = append(fanouts, sortedSet(alts))
			for _, n := range next {
				st := state{Scope: n.scope, Prov: n.prov}
				if ws.seen[st] {
					p := append(append([]string(nil), ws.path...), n.scope+"/"+n.prov)
					outs = append(outs, det{kind: OutcomeCycle, path: p, crossScope: crossesScope(p)})
					continue
				}
				seen := cloneSeen(ws.seen)
				seen[st] = true
				stack = append(stack, walkState{
					scope: n.scope, prov: n.prov,
					path: append(append([]string(nil), ws.path...), n.scope+"/"+n.prov),
					seen: seen,
				})
			}
		}
	}
	return outs, fanouts
}

// succ is a resolved forward successor in its destination scope.
type succ struct {
	scope string
	prov  string
}

// liveSuccessors returns the distinct, eligible successors of a forward for
// symbol s from provider p in scope q.
func (e *env) liveSuccessors(q, p, s string) []succ {
	fwds := e.forwards(p, s)
	seen := map[succ]bool{}
	var out []succ
	for _, f := range fwds {
		dest := f.Scope
		if dest == "" {
			dest = q
		}
		if !e.eligible(f.Target, dest) {
			continue
		}
		n := succ{scope: dest, prov: f.Target}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].scope != out[b].scope {
			return out[a].scope < out[b].scope
		}
		return out[a].prov < out[b].prov
	})
	return out
}

func cloneSeen(in map[state]bool) map[state]bool {
	out := make(map[state]bool, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func crossesScope(path []string) bool {
	first := ""
	for i, hop := range path {
		q := scopeOfHop(hop)
		if i == 0 {
			first = q
			continue
		}
		if q != first {
			return true
		}
	}
	return false
}

func scopeOfHop(hop string) string {
	for i := 0; i < len(hop); i++ {
		if hop[i] == '/' {
			return hop[:i]
		}
	}
	return hop
}

// Binding is the deterministic capability binding for one (scope, symbol).
type Binding struct {
	Scope  string `json:"scope"`
	Symbol string `json:"symbol"`
	// Status: bound | ambiguous | cycle | missing | conflict.
	Status string `json:"status"`
	// Provider is the unique final supplier when Status == "bound".
	Provider string `json:"provider,omitempty"`
	// Capabilities is the single conferred set when Status == "bound".
	Capabilities []string `json:"capabilities,omitempty"`
	// ProvenCapabilities is what every resolving branch agrees on.
	ProvenCapabilities []string `json:"provenCapabilities,omitempty"`
	// PossibleCapabilities is the union over resolving branches.
	PossibleCapabilities []string `json:"possibleCapabilities,omitempty"`
	// UnprovenCapabilities is Possible minus Proven: the capability gap that no
	// single resolution can certify ("未证区间").
	UnprovenCapabilities []string `json:"unprovenCapabilities,omitempty"`
	// Alternatives lists competing final suppliers.
	Alternatives []string `json:"alternatives,omitempty"`
	// SupplierUnproven flags multiple equivalent suppliers with identical
	// capabilities: the capability is proven but the supplier is not.
	SupplierUnproven bool `json:"supplierUnproven,omitempty"`
	// Choices is the auditable trail of every enumerated branch.
	Choices []Choice `json:"choices,omitempty"`
	// CrossScopeCycle flags a resolution whose walk left its origin scope.
	CrossScopeCycle bool `json:"crossScopeCycle,omitempty"`
	// LateBindingConflict flags branches that resolve to different suppliers
	// conferring different capabilities.
	LateBindingConflict bool `json:"lateBindingConflict,omitempty"`
}

// computeBinding enumerates all branches for one (scope, symbol) under env e
// and folds them into a deterministic Binding.
func (e *env) computeBinding(k bindingKey) Binding {
	b := Binding{Scope: k.Scope, Symbol: k.Symbol}
	outs, fanouts, _ := e.enumerateStarts(k.Scope, k.Symbol)

	var resolved []det
	var finals []string
	cycle := false
	for _, o := range outs {
		switch o.kind {
		case OutcomeResolved:
			resolved = append(resolved, o)
			finals = append(finals, o.final)
		case OutcomeCycle:
			cycle = true
			if o.crossScope {
				b.CrossScopeCycle = true
			}
		}
	}

	b.Choices = e.buildChoices(b.Scope, k.Symbol, outs, fanouts)

	if len(resolved) == 0 {
		switch {
		case cycle:
			b.Status = "cycle"
		default:
			b.Status = "missing"
		}
		return b
	}

	// Capabilities are per (final provider, origin scope): the same forwarded
	// name inherits different capabilities in different load scopes.
	capByFinal := map[string][]string{}
	var capSets [][]string
	for _, o := range resolved {
		caps, ok := capByFinal[o.final]
		if !ok {
			caps = e.capabilities(o.final, b.Scope)
			capByFinal[o.final] = caps
		}
		capSets = append(capSets, caps)
	}
	proven := intersectSets(capSets)
	possible := unionSets(capSets)
	b.ProvenCapabilities = proven
	b.PossibleCapabilities = possible
	b.UnprovenCapabilities = setDiff(possible, proven)

	distinct := sortedSet(finals)
	b.Alternatives = distinct

	if len(distinct) == 1 && len(fanouts) == 0 {
		b.Status = "bound"
		b.Provider = distinct[0]
		b.Capabilities = proven
		b.Alternatives = nil
		return b
	}

	// More than one supplier (or a surviving fan-out): the deferred supply is
	// not unique.
	if len(distinct) > 1 && capsAgree(capByFinal, distinct) && len(fanouts) == 0 {
		// Equivalent suppliers: capabilities proven, supplier unproven.
		b.Status = "ambiguous"
		b.SupplierUnproven = true
		return b
	}
	// Genuine late-binding conflict: suppliers confer different capabilities
	// (or a fan-out leaves a branch unresolved).
	b.Status = "conflict"
	b.LateBindingConflict = true
	if len(fanouts) > 0 {
		for _, f := range fanouts {
			b.Alternatives = append(b.Alternatives, f...)
		}
		b.Alternatives = sortedSet(b.Alternatives)
	}
	return b
}

func capsAgree(capByFinal map[string][]string, finals []string) bool {
	if len(finals) < 2 {
		return true
	}
	first := capByFinal[finals[0]]
	for _, f := range finals[1:] {
		if !capsEqual(first, capByFinal[f]) {
			return false
		}
	}
	return true
}

func (e *env) buildChoices(scope, symbol string, outs []det, fanouts [][]string) []Choice {
	var choices []Choice
	for _, o := range outs {
		c := Choice{
			Start: firstHopProv(o.path), Outcome: o.kind, Final: o.final,
			Path: o.path, CrossScope: o.crossScope,
		}
		if o.kind == OutcomeResolved {
			c.Caps = e.capabilities(o.final, scope)
		}
		choices = append(choices, c)
	}
	for _, f := range fanouts {
		choices = append(choices, Choice{Outcome: OutcomeAmbiguous, Alternatives: f})
	}
	sort.SliceStable(choices, func(i, j int) bool {
		a, b := choices[i], choices[j]
		if a.Outcome != b.Outcome {
			return a.Outcome < b.Outcome
		}
		if a.Start != b.Start {
			return a.Start < b.Start
		}
		return a.Final < b.Final
	})
	return choices
}

func firstHopProv(path []string) string {
	if len(path) == 0 {
		return ""
	}
	return providerFromHop(path[0])
}

func providerFromHop(hop string) string {
	for i := 0; i < len(hop); i++ {
		if hop[i] == '/' {
			return hop[i+1:]
		}
	}
	return hop
}

func setDiff(a, b []string) []string {
	bs := map[string]bool{}
	for _, s := range b {
		bs[s] = true
	}
	var out []string
	for _, s := range a {
		if !bs[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
