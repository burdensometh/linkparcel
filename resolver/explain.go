package resolver

import (
	"fmt"
	"sort"

	"linkparcel/object"
)

type Candidate struct {
	Origin       Origin         `json:"origin"`
	Binding      object.Binding `json:"binding"`
	SelectedUnit *int           `json:"selected_unit,omitempty"`
	SymbolIndex  *int           `json:"symbol_index,omitempty"`
	Winner       bool           `json:"winner,omitempty"`
}

type Use struct {
	Origin  Origin           `json:"origin"`
	Section string           `json:"section"`
	Offset  uint32           `json:"offset"`
	Kind    object.RelocKind `json:"kind"`
	Binding object.Binding   `json:"binding"`
	Local   bool             `json:"local,omitempty"`
	Target  *Ref             `json:"target,omitempty"`
}

type Explanation struct {
	Name        string      `json:"name"`
	Root        bool        `json:"root"`
	Candidates  []Candidate `json:"candidates"`
	Uses        []Use       `json:"uses"`
	UnboundWeak int         `json:"unbound_weak"`
}

type explanationIndex struct {
	inputs   []Input
	plan     *Plan
	byMember map[memberKey]int
}

func Explain(inputs []Input, roots []string, names []string) ([]Explanation, error) {
	plan, err := Resolve(inputs, roots)
	if err != nil {
		return nil, err
	}
	index := explanationIndex{
		inputs: inputs, plan: plan,
		byMember: make(map[memberKey]int, len(plan.Units)),
	}
	for n, unit := range plan.Units {
		index.byMember[memberKey{input: unit.Origin.Input, index: unit.Origin.Member}] = n
	}
	if len(names) == 0 {
		names = referencedNames(plan)
	}
	out := make([]Explanation, 0, len(names))
	seen := make(map[string]bool, len(names))
	rootNames := make(map[string]bool, len(roots))
	for _, root := range roots {
		rootNames[root] = true
	}
	for _, name := range names {
		if err := object.CheckName(name); err != nil {
			return nil, fmt.Errorf("explain name %q: %w", name, err)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		row := Explanation{Name: name, Root: rootNames[name], Candidates: []Candidate{}, Uses: []Use{}}
		if err := index.addCandidates(&row); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := index.addUses(out); err != nil {
		return nil, err
	}
	return out, nil
}

func referencedNames(p *Plan) []string {
	names := make(map[string]bool)
	for name := range p.Definitions {
		names[name] = true
	}
	for _, u := range p.Units {
		for _, r := range u.Object.Relocations {
			names[u.Object.Symbols[r.Symbol].Name] = true
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (x *explanationIndex) addCandidates(row *Explanation) error {
	winner, chosen := x.plan.Definitions[row.Name]
	for n, input := range x.inputs {
		if input.Archive == nil {
			ui := x.byMember[memberKey{input: n, index: -1}]
			unit := x.plan.Units[ui]
			if sym, found := definedSymbol(unit.Object, row.Name); found {
				row.Candidates = append(row.Candidates, Candidate{
					Origin: unit.Origin, Binding: unit.Object.Symbols[sym].Binding,
					SelectedUnit: &ui, SymbolIndex: &sym,
					Winner: chosen && winner == (Ref{Unit: ui, Symbol: sym}),
				})
			}
			continue
		}
		for _, p := range input.Archive.Candidates(row.Name) {
			c, err := x.archiveCandidate(n, input, row.Name, p.Member, p.Binding, winner, chosen)
			if err != nil {
				return err
			}
			row.Candidates = append(row.Candidates, c)
		}
	}
	return nil
}

func (x *explanationIndex) archiveCandidate(n int, input Input, name string, member int, binding object.Binding, winner Ref, chosen bool) (Candidate, error) {
	meta, _ := input.Archive.Member(member)
	label := input.Label
	if label == "" {
		label = input.Archive.Name()
	}
	origin := Origin{Input: n, Member: member, Label: fmt.Sprintf("%s(%s)", label, meta.Name)}
	c := Candidate{Origin: origin, Binding: binding}
	ui, selected := x.byMember[memberKey{input: n, index: member}]
	if !selected {
		return c, nil
	}
	sym, ok := definedSymbol(x.plan.Units[ui].Object, name)
	if !ok {
		return Candidate{}, fmt.Errorf("selected archive provider %s lost symbol %q", origin.Label, name)
	}
	c.SelectedUnit = &ui
	c.SymbolIndex = &sym
	c.Winner = chosen && winner == (Ref{Unit: ui, Symbol: sym})
	return c, nil
}

func definedSymbol(o *object.Object, name string) (int, bool) {
	for n, s := range o.Symbols {
		if s.Name == name && s.Defined() && s.Binding != object.Local {
			return n, true
		}
	}
	return 0, false
}

func (x *explanationIndex) addUses(rows []Explanation) error {
	byName := make(map[string]int, len(rows))
	for n, r := range rows {
		byName[r.Name] = n
	}
	for ui, u := range x.plan.Units {
		for _, r := range u.Object.Relocations {
			s := u.Object.Symbols[r.Symbol]
			row, found := byName[s.Name]
			if !found {
				continue
			}
			use := Use{
				Origin: u.Origin, Section: u.Object.Sections[r.Section].Name,
				Offset: r.Offset, Kind: r.Kind, Binding: s.Binding,
				Local: s.Binding == object.Local,
			}
			target, ok, err := x.plan.ResolveRef(Ref{Unit: ui, Symbol: r.Symbol})
			if err != nil {
				return err
			}
			if ok {
				use.Target = &target
			} else {
				rows[row].UnboundWeak++
			}
			rows[row].Uses = append(rows[row].Uses, use)
		}
	}
	return nil
}
