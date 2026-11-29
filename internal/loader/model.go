package loader

import (
	"sort"
)

// state identifies a point in a symbol-resolution walk: a provider observed
// from a particular load scope.
type state struct {
	Scope string
	Prov  string
}

// env holds the immutable graph plus the liveness predicate for one evaluation
// mode. It is built fresh per analysis and never mutates the Spec.
type env struct {
	spec    *Spec
	provBy  map[string]*Provider
	scopes  map[string]*Scope
	parents map[string]string
	// live reports whether a provider is available in the current mode.
	// Pinned evaluation passes an always-true predicate (retirement ignored);
	// unpinned evaluation passes a generation snapshot.
	live func(id string) bool
}

func newEnv(spec *Spec, live func(string) bool) *env {
	e := &env{
		spec:    spec,
		provBy:  make(map[string]*Provider, len(spec.Providers)),
		scopes:  make(map[string]*Scope, len(spec.Scopes)),
		parents: make(map[string]string, len(spec.Scopes)),
		live:    live,
	}
	if e.live == nil {
		e.live = func(string) bool { return true }
	}
	for i := range spec.Providers {
		e.provBy[spec.Providers[i].ID] = &spec.Providers[i]
	}
	for i := range spec.Scopes {
		e.scopes[spec.Scopes[i].ID] = &spec.Scopes[i]
		e.parents[spec.Scopes[i].ID] = spec.Scopes[i].Parent
	}
	return e
}

// allLiveEnv ignores retirement; it models the already-opened session's frozen
// import graph ("已打开会话固定住一份导入图").
func allLiveEnv(spec *Spec) *env {
	return newEnv(spec, func(string) bool { return true })
}

// genEnv snapshots liveness after the first g cleanup stages.
func genEnv(spec *Spec, g int) *env {
	dead := retiredBy(spec, g)
	return newEnv(spec, func(id string) bool { return !dead[id] })
}

// retiredBy returns the set of providers retired within the first g stages.
func retiredBy(spec *Spec, g int) map[string]bool {
	dead := map[string]bool{}
	for i := 0; i < g && i < len(spec.Cleanup); i++ {
		for _, id := range spec.Cleanup[i] {
			dead[id] = true
		}
	}
	return dead
}

// maxGeneration is the number of cleanup stages; generation g ranges over
// [0, maxGeneration].
func maxGeneration(spec *Spec) int { return len(spec.Cleanup) }

// visibleIn reports whether provider p may be loaded in scope q.
func (e *env) visibleIn(p, q string) bool {
	pr := e.provBy[p]
	if pr == nil {
		return false
	}
	if len(pr.Scopes) == 0 {
		return true
	}
	for _, s := range pr.Scopes {
		if s == q {
			return true
		}
	}
	return false
}

// deniedIn reports whether scope q (or any ancestor) denies provider p.
// Denial is inherited by descendants and an alias in a child cannot erase it
// ("父加载域的拒绝不能被子域中的别名抹去").
func (e *env) deniedIn(p, q string) bool {
	seen := map[string]bool{}
	for cur := q; cur != "" && !seen[cur]; {
		seen[cur] = true
		if sc := e.scopes[cur]; sc != nil {
			for _, d := range sc.Denied {
				if d == p {
					return true
				}
			}
		}
		cur = e.parents[cur]
	}
	return false
}

// eligible reports whether provider p can participate in resolution inside
// scope q under the current liveness mode.
func (e *env) eligible(p, q string) bool {
	return e.provBy[p] != nil && e.live(p) && e.visibleIn(p, q) && !e.deniedIn(p, q)
}

// exports reports whether provider p furnishes symbol s locally.
func (e *env) exports(p, s string) bool {
	pr := e.provBy[p]
	if pr == nil {
		return false
	}
	for _, x := range pr.Exports {
		if x == s {
			return true
		}
	}
	return false
}

// forwards returns the forward declarations of p for symbol s, sorted.
func (e *env) forwards(p, s string) []Forward {
	pr := e.provBy[p]
	if pr == nil {
		return nil
	}
	var out []Forward
	for _, f := range pr.Forwards {
		if f.Symbol == s {
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Target < out[b].Target })
	return out
}

// capabilities returns the capability set a provider confers to an import made
// from scope q. Scope overrides realize "同一转发名在不同装载域必须继承不同的
// 能力"; otherwise the provider's declared (or tier-default) set applies.
func (e *env) capabilities(p, q string) []string {
	pr := e.provBy[p]
	if pr == nil {
		return nil
	}
	if caps, ok := pr.ScopeCaps[q]; ok && len(caps) > 0 {
		return sortedSet(caps)
	}
	if len(pr.Capabilities) > 0 {
		return sortedSet(pr.Capabilities)
	}
	return sortedSet(defaultCapabilities[pr.Tier])
}

// candidateStarts returns providers that can begin resolving symbol s from
// scope q, honoring the versioned import table when present.
func (e *env) candidateStarts(q, s string) []string {
	set := map[string]bool{}
	var versionHint int
	fromImports := false
	for _, imp := range e.spec.Imports {
		if imp.Symbol != s || imp.Scope != q {
			continue
		}
		fromImports = true
		if imp.Version > 0 {
			versionHint = imp.Version
		}
		if e.eligible(imp.Provider, q) && e.versionOK(imp.Provider, imp.Version) &&
			(e.exports(imp.Provider, s) || len(e.forwards(imp.Provider, s)) > 0) {
			set[imp.Provider] = true
		}
	}
	if fromImports {
		return sortedKeys(set)
	}
	// Synthesized import graph: any eligible provider exporting or forwarding s.
	_ = versionHint
	for _, p := range e.spec.Providers {
		if !e.eligible(p.ID, q) {
			continue
		}
		if e.exports(p.ID, s) || len(e.forwards(p.ID, s)) > 0 {
			set[p.ID] = true
		}
	}
	return sortedKeys(set)
}

func (e *env) versionOK(p string, want int) bool {
	if want <= 0 {
		return true
	}
	pr := e.provBy[p]
	if pr == nil {
		return false
	}
	return pr.Version == 0 || pr.Version == want
}

// keys enumerates every (scope, symbol) binding the import graph asks about.
func (e *env) keys() []bindingKey {
	seen := map[bindingKey]bool{}
	var out []bindingKey
	add := func(q, s string) {
		k := bindingKey{Scope: q, Symbol: s}
		if q == "" || s == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, k)
	}
	if len(e.spec.Imports) > 0 {
		for _, imp := range e.spec.Imports {
			add(imp.Scope, imp.Symbol)
		}
	}
	for _, sc := range e.spec.Scopes {
		for _, sym := range e.spec.Symbols {
			add(sc.ID, sym)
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

type bindingKey struct {
	Scope  string `json:"scope"`
	Symbol string `json:"symbol"`
}

func sortedSet(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func intersectSets(sets [][]string) []string {
	if len(sets) == 0 {
		return nil
	}
	count := map[string]int{}
	for _, set := range sets {
		seen := map[string]bool{}
		for _, s := range set {
			if seen[s] {
				continue
			}
			seen[s] = true
			count[s]++
		}
	}
	var out []string
	for s, c := range count {
		if c == len(sets) {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func unionSets(sets [][]string) []string {
	m := map[string]bool{}
	for _, set := range sets {
		for _, s := range set {
			m[s] = true
		}
	}
	return sortedSet(mapKeys(m))
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func capsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
