package loader

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Tier classes a synthetic provider. The prompt contrasts "普通库" (plain) with
// "受信库" (trusted); the only semantic difference is the extra capability a
// trusted provider may confer.
const (
	TierPlain   = "plain"
	TierTrusted = "trusted"
)

// defaultCapabilities is what a provider of each tier confers when the input
// does not spell capabilities out explicitly.
var defaultCapabilities = map[string][]string{
	TierPlain:   {"load"},
	TierTrusted: {"load", "trust"},
}

// Forward is a symbol forwarding ("re-export") declaration: while resolving
// Symbol via Source, continue at Target. If Scope is non-empty the resolution
// jumps into that load scope, which is what makes cross-scope cycles possible.
type Forward struct {
	Source string `json:"from"`
	Symbol string `json:"symbol"`
	Target string `json:"to"`
	Scope  string `json:"scope"`
}

// Provider is one synthetic module/library.
type Provider struct {
	ID           string    `json:"id"`
	Tier         string    `json:"tier"`
	Version      int       `json:"version"`
	Exports      []string  `json:"exports"`
	Capabilities []string  `json:"capabilities"`
	Forwards     []Forward `json:"forwards"`
	// Scopes restricts which load scopes may resolve through this provider.
	// A nil slice means "use the tier default" (see visibleIn).
	Scopes []string `json:"scopes"`
	// ScopeCaps optionally overrides Capabilities per load scope, so that the
	// same forwarded name inherits different capabilities in different scopes.
	ScopeCaps map[string][]string `json:"scopeCapabilities"`
}

// Scope is a load scope ("装载域"); scopes form a forest via Parent.
type Scope struct {
	ID     string `json:"id"`
	Parent string `json:"parent"`
	// Denied lists providers this scope refuses. Denial is inherited by all
	// descendants and cannot be undone by a child alias (see deniedIn).
	Denied []string `json:"denied"`
}

// Import is one entry of the versioned import table.
type Import struct {
	Symbol   string `json:"symbol"`
	Scope    string `json:"scope"`
	Provider string `json:"provider"`
	Version  int    `json:"version"`
}

// Spec is the normalized, parsed input.
type Spec struct {
	Providers []Provider
	Scopes    []Scope
	Symbols   []string
	Imports   []Import
	// Cleanup is an ordered list of stages. Events inside a stage retire
	// concurrently (their relative order is an interleaving choice); stages
	// run in the listed order.
	Cleanup [][]string
	// Pinned is the generation fixed by the already-opened session. HasPin
	// distinguishes "pinned at generation 0" from "no pin".
	Pinned int
	HasPin bool
	// Minimal marks a synthesized graph (bare provider/scope names and index
	// redirects, no explicit export lists). In minimal mode every provider
	// exports every declared symbol, which is what "普通库和受信库都导出了同名
	// 虚拟符号" describes.
	Minimal bool
}

// ParseSpec decodes the JSON input. It is deliberately tolerant so the minimal
// public fixture (string provider/scope lists plus index redirects) and the
// richer documented schema both load through the same path.
func ParseSpec(raw []byte) (*Spec, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse top-level object: %w", err)
	}

	providers, err := parseProviders(top["providers"])
	if err != nil {
		return nil, err
	}
	scopes, err := parseScopes(top["scopes"])
	if err != nil {
		return nil, err
	}

	symbols := parseSymbolList(top)

	// Index redirects: [[from,to],...] applied to every declared symbol.
	if rawRedir, ok := top["redirects"]; ok {
		if err := applyIndexRedirects(providers, symbols, rawRedir); err != nil {
			return nil, err
		}
	}
	// Explicit forward declarations are also accepted at the top level.
	if rawFwd, ok := top["forwards"]; ok {
		if err := parseTopForwards(providers, rawFwd); err != nil {
			return nil, err
		}
	}

	imports, err := parseImports(top["imports"])
	if err != nil {
		return nil, err
	}

	cleanup, err := parseCleanup(top["cleanupOrder"])
	if err != nil {
		return nil, err
	}

	spec := &Spec{
		Providers: providers,
		Scopes:    scopes,
		Symbols:   symbols,
		Imports:   imports,
		Cleanup:   cleanup,
		Minimal:   isMinimal(top),
	}
	if rawPin, ok := top["pinnedGeneration"]; ok {
		var p int
		if err := json.Unmarshal(rawPin, &p); err != nil {
			return nil, fmt.Errorf("pinnedGeneration: %w", err)
		}
		spec.Pinned = p
		spec.HasPin = true
	}

	spec.normalize()
	return spec, nil
}

func parseProviders(raw json.RawMessage) ([]Provider, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("providers: %w", err)
	}
	out := make([]Provider, 0, len(items))
	for i, item := range items {
		var name string
		if err := json.Unmarshal(item, &name); err == nil {
			name = strings.TrimSpace(name)
			p := Provider{ID: name, Tier: deriveTier(name)}
			if p.Tier == "" {
				p.Tier = TierPlain
			}
			out = append(out, p)
			continue
		}
		var dto struct {
			ID           string              `json:"id"`
			Name         string              `json:"name"`
			Tier         string              `json:"tier"`
			Version      int                 `json:"version"`
			Exports      []string            `json:"exports"`
			Symbols      []string            `json:"symbols"`
			Capabilities []string            `json:"capabilities"`
			Scopes       []string            `json:"scopes"`
			ScopeCaps    map[string][]string `json:"scopeCapabilities"`
			Forwards     json.RawMessage     `json:"forwards"`
		}
		if err := json.Unmarshal(item, &dto); err != nil {
			return nil, fmt.Errorf("provider[%d]: %w", i, err)
		}
		id := strings.TrimSpace(dto.ID)
		if id == "" {
			id = strings.TrimSpace(dto.Name)
		}
		if id == "" {
			return nil, fmt.Errorf("provider[%d]: missing id/name", i)
		}
		tier := strings.ToLower(strings.TrimSpace(dto.Tier))
		if tier == "" {
			tier = deriveTier(id)
		}
		if tier == "" {
			tier = TierPlain
		}
		exports := dto.Exports
		if len(exports) == 0 {
			exports = dto.Symbols
		}
		p := Provider{
			ID:           id,
			Tier:         tier,
			Version:      dto.Version,
			Exports:      cleanStrings(exports),
			Capabilities: cleanStrings(dto.Capabilities),
			Scopes:       cleanStrings(dto.Scopes),
			ScopeCaps:    cleanScopeCaps(dto.ScopeCaps),
		}
		if len(dto.Forwards) > 0 {
			fwds, err := parseForwards(dto.Forwards, id)
			if err != nil {
				return nil, fmt.Errorf("provider %q forwards: %w", id, err)
			}
			p.Forwards = fwds
		}
		out = append(out, p)
	}
	return out, nil
}

// parseForwards accepts either an object {symbol: target|targets|{to,scope}}
// or an array of {symbol,to,scope} entries.
func parseForwards(raw json.RawMessage, source string) ([]Forward, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var out []Forward
	if trimmed[0] == '[' {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		for _, item := range list {
			var dto struct {
				From   string `json:"from"`
				Symbol string `json:"symbol"`
				To     string `json:"to"`
				Scope  string `json:"scope"`
			}
			if err := json.Unmarshal(item, &dto); err != nil {
				return nil, err
			}
			src := dto.From
			if src == "" {
				src = source
			}
			if dto.Symbol == "" || dto.To == "" {
				return nil, fmt.Errorf("forward entry needs symbol and to")
			}
			out = append(out, Forward{Source: src, Symbol: dto.Symbol, Target: dto.To, Scope: dto.Scope})
		}
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, sym := range keys {
		val := obj[sym]
		var one string
		if err := json.Unmarshal(val, &one); err == nil {
			out = append(out, Forward{Source: source, Symbol: sym, Target: one})
			continue
		}
		var many []string
		if err := json.Unmarshal(val, &many); err == nil {
			for _, t := range many {
				out = append(out, Forward{Source: source, Symbol: sym, Target: t})
			}
			continue
		}
		var dto struct {
			To    string `json:"to"`
			Scope string `json:"scope"`
		}
		if err := json.Unmarshal(val, &dto); err != nil {
			return nil, fmt.Errorf("forward for %q: %w", sym, err)
		}
		out = append(out, Forward{Source: source, Symbol: sym, Target: dto.To, Scope: dto.Scope})
	}
	return out, nil
}

// parseTopForwards accepts either an array of {from,symbol,to,scope} entries or
// an object keyed by source provider, each value being a per-provider forwards
// spec (see parseForwards).
func parseTopForwards(providers []Provider, raw json.RawMessage) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '[' {
		fwds, err := parseForwards(raw, "")
		if err != nil {
			return fmt.Errorf("top-level forwards: %w", err)
		}
		for _, f := range fwds {
			idx := findProvider(providers, f.Source)
			if idx < 0 {
				return fmt.Errorf("top-level forwards: unknown source %q", f.Source)
			}
			providers[idx].Forwards = append(providers[idx].Forwards, f)
		}
		return nil
	}
	var bySource map[string]json.RawMessage
	if err := json.Unmarshal(raw, &bySource); err != nil {
		return fmt.Errorf("top-level forwards: %w", err)
	}
	sources := make([]string, 0, len(bySource))
	for src := range bySource {
		sources = append(sources, src)
	}
	sort.Strings(sources)
	for _, src := range sources {
		idx := findProvider(providers, src)
		if idx < 0 {
			return fmt.Errorf("top-level forwards: unknown source %q", src)
		}
		fwds, err := parseForwards(bySource[src], src)
		if err != nil {
			return fmt.Errorf("top-level forwards for %q: %w", src, err)
		}
		providers[idx].Forwards = append(providers[idx].Forwards, fwds...)
	}
	return nil
}

func parseScopes(raw json.RawMessage) ([]Scope, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("scopes: %w", err)
	}
	out := make([]Scope, 0, len(items))
	names := make([]string, 0, len(items))
	for i, item := range items {
		var name string
		if err := json.Unmarshal(item, &name); err == nil {
			name = strings.TrimSpace(name)
			if name == "" {
				return nil, fmt.Errorf("scope[%d]: empty name", i)
			}
			names = append(names, name)
			out = append(out, Scope{ID: name})
			continue
		}
		var dto struct {
			ID     string   `json:"id"`
			Name   string   `json:"name"`
			Parent string   `json:"parent"`
			Denied []string `json:"denied"`
		}
		if err := json.Unmarshal(item, &dto); err != nil {
			return nil, fmt.Errorf("scope[%d]: %w", i, err)
		}
		id := dto.ID
		if id == "" {
			id = dto.Name
		}
		if id == "" {
			return nil, fmt.Errorf("scope[%d]: missing id/name", i)
		}
		out = append(out, Scope{ID: id, Parent: dto.Parent, Denied: cleanStrings(dto.Denied)})
	}
	// String scopes: first listed is the root, the rest are its children.
	if len(names) == len(out) && len(names) > 0 {
		root := names[0]
		rootSeen := false
		for i := range out {
			if out[i].Parent == "" && out[i].ID == root && !rootSeen {
				rootSeen = true
				continue
			}
			if out[i].Parent == "" && out[i].ID != root {
				out[i].Parent = root
			}
		}
	}
	return out, nil
}

func parseSymbolList(top map[string]json.RawMessage) []string {
	var out []string
	if raw, ok := top["symbols"]; ok {
		_ = json.Unmarshal(raw, &out)
	}
	if raw, ok := top["symbol"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil && s != "" {
			out = append(out, s)
		}
	}
	return cleanStrings(out)
}

func applyIndexRedirects(providers []Provider, symbols []string, raw json.RawMessage) error {
	var pairs [][]int
	if err := json.Unmarshal(raw, &pairs); err != nil {
		return fmt.Errorf("redirects: %w", err)
	}
	for _, pair := range pairs {
		if len(pair) < 2 {
			return fmt.Errorf("redirects: need [from,to] pairs, got %v", pair)
		}
		from, to := pair[0], pair[1]
		if from < 0 || from >= len(providers) || to < 0 || to >= len(providers) {
			return fmt.Errorf("redirects: index out of range %v", pair)
		}
		for _, sym := range symbols {
			providers[from].Forwards = append(providers[from].Forwards,
				Forward{Source: providers[from].ID, Symbol: sym, Target: providers[to].ID})
		}
	}
	return nil
}

func parseImports(raw json.RawMessage) ([]Import, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("imports: %w", err)
	}
	out := make([]Import, 0, len(list))
	for i, item := range list {
		var dto struct {
			Symbol        string `json:"symbol"`
			Scope         string `json:"scope"`
			Provider      string `json:"provider"`
			ProviderIndex *int   `json:"providerIndex"`
			Version       int    `json:"version"`
		}
		if err := json.Unmarshal(item, &dto); err != nil {
			return nil, fmt.Errorf("import[%d]: %w", i, err)
		}
		if dto.ProviderIndex != nil && dto.Provider == "" {
			dto.Provider = "#" + strconv.Itoa(*dto.ProviderIndex)
		}
		if dto.Symbol == "" || dto.Scope == "" || dto.Provider == "" {
			return nil, fmt.Errorf("import[%d]: need symbol, scope, provider", i)
		}
		out = append(out, Import{Symbol: dto.Symbol, Scope: dto.Scope, Provider: dto.Provider, Version: dto.Version})
	}
	return out, nil
}

func parseCleanup(raw json.RawMessage) ([][]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	// Preferred: [["a"],["b","c"]] stages of concurrent retirements.
	var stages [][]string
	if err := json.Unmarshal(raw, &stages); err == nil {
		return cleanStages(stages), nil
	}
	// Fallback: ["a","b"] total order, one provider per stage.
	var flat []string
	if err := json.Unmarshal(raw, &flat); err == nil {
		out := make([][]string, 0, len(flat))
		for _, p := range flat {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, []string{p})
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("cleanupOrder: want list of strings or list of stages")
}

func cleanStages(in [][]string) [][]string {
	out := make([][]string, 0, len(in))
	for _, st := range in {
		c := cleanStrings(st)
		if len(c) > 0 {
			out = append(out, c)
		}
	}
	return out
}

func cleanScopeCaps(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = cleanStrings(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func deriveTier(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "trust"):
		return TierTrusted
	case strings.Contains(l, "plain"), strings.Contains(l, "normal"), strings.Contains(l, "untrust"):
		return TierPlain
	}
	return ""
}

func findProvider(providers []Provider, id string) int {
	for i := range providers {
		if providers[i].ID == id {
			return i
		}
	}
	return -1
}

// isMinimal reports whether the input is the bare synthesized form: providers
// and scopes are plain strings and exports/imports/capabilities are absent.
func isMinimal(top map[string]json.RawMessage) bool {
	for _, key := range []string{"imports", "cleanupOrder", "capabilities"} {
		if raw, ok := top[key]; ok && len(raw) > 0 && string(raw) != "null" {
			return false
		}
	}
	if raw, ok := top["providers"]; ok {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return false
		}
		for _, item := range items {
			var name string
			if err := json.Unmarshal(item, &name); err != nil {
				return false
			}
		}
	}
	return true
}

// normalize deduplicates, fills defaults, and orders everything so downstream
// analysis is deterministic.
func (s *Spec) normalize() {
	// Providers: drop duplicates, resolve "#index" references, sort by ID.
	for i := range s.Providers {
		p := &s.Providers[i]
		p.Tier = strings.ToLower(strings.TrimSpace(p.Tier))
		if p.Tier == "" {
			p.Tier = deriveTier(p.ID)
		}
		if p.Tier == "" {
			p.Tier = TierPlain
		}
		p.Exports = cleanStrings(p.Exports)
		p.Capabilities = cleanStrings(p.Capabilities)
		p.Scopes = cleanStrings(p.Scopes)
		sort.SliceStable(p.Forwards, func(a, b int) bool {
			if p.Forwards[a].Symbol != p.Forwards[b].Symbol {
				return p.Forwards[a].Symbol < p.Forwards[b].Symbol
			}
			return p.Forwards[a].Target < p.Forwards[b].Target
		})
	}
	// Resolve "#i" import providers to actual provider IDs before sorting.
	for i := range s.Imports {
		imp := &s.Imports[i]
		if strings.HasPrefix(imp.Provider, "#") {
			if idx, err := strconv.Atoi(strings.TrimPrefix(imp.Provider, "#")); err == nil &&
				idx >= 0 && idx < len(s.Providers) {
				imp.Provider = s.Providers[idx].ID
			}
		}
	}
	sort.SliceStable(s.Providers, func(a, b int) bool { return s.Providers[a].ID < s.Providers[b].ID })

	// Symbols: gather from explicit list, exports, forwards and imports.
	symSet := map[string]bool{}
	for _, sym := range s.Symbols {
		symSet[sym] = true
	}
	for _, p := range s.Providers {
		for _, e := range p.Exports {
			symSet[e] = true
		}
		for _, f := range p.Forwards {
			if f.Symbol != "" {
				symSet[f.Symbol] = true
			}
		}
	}
	for _, imp := range s.Imports {
		symSet[imp.Symbol] = true
	}
	s.Symbols = sortedKeys(symSet)

	// Scopes: dedupe, ensure a root exists for string-derived scopes.
	if len(s.Scopes) > 0 {
		seen := map[string]bool{}
		uniq := s.Scopes[:0]
		for _, sc := range s.Scopes {
			if sc.ID == "" || seen[sc.ID] {
				continue
			}
			seen[sc.ID] = true
			if sc.Parent == sc.ID {
				sc.Parent = ""
			}
			uniq = append(uniq, sc)
		}
		s.Scopes = uniq
		if !hasRoot(s.Scopes) {
			s.Scopes[0].Parent = ""
		}
		for i := range s.Scopes {
			s.Scopes[i].Denied = cleanStrings(s.Scopes[i].Denied)
		}
		sort.SliceStable(s.Scopes, func(a, b int) bool { return s.Scopes[a].ID < s.Scopes[b].ID })
	}
	// Imports sorted for determinism.
	sort.SliceStable(s.Imports, func(a, b int) bool {
		x, y := s.Imports[a], s.Imports[b]
		if x.Symbol != y.Symbol {
			return x.Symbol < y.Symbol
		}
		if x.Scope != y.Scope {
			return x.Scope < y.Scope
		}
		if x.Provider != y.Provider {
			return x.Provider < y.Provider
		}
		return x.Version < y.Version
	})
	// Events within a cleanup stage are concurrent (a set); sort them so the
	// canonical order is independent of how the input lists them.
	for i := range s.Cleanup {
		sort.Strings(s.Cleanup[i])
	}
}

func hasRoot(scopes []Scope) bool {
	for _, sc := range scopes {
		if sc.Parent == "" {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
