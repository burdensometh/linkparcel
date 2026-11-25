package resolver

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"linkparcel/archive"
	"linkparcel/object"
)

const MaxUnits = 4096

type Input struct {
	Label   string
	Object  *object.Object
	Archive *archive.Archive
}

type Origin struct {
	Input  int    `json:"input"`
	Member int    `json:"member"`
	Label  string `json:"label"`
}

type Unit struct {
	Origin Origin
	Object *object.Object
}

type Ref struct {
	Unit   int `json:"unit"`
	Symbol int `json:"symbol"`
}

type Demand struct {
	Name string `json:"name"`
	From *Ref   `json:"from,omitempty"`
}

type Extraction struct {
	Origin Origin `json:"origin"`
	Demand Demand `json:"demand"`
	Unit   int    `json:"unit"`
}

type Plan struct {
	Units       []Unit
	Definitions map[string]Ref
	Extraction  []Extraction
	Roots       []string
}

type Conflict struct {
	Name   string
	First  Origin
	Second Origin
}

func (e *Conflict) Error() string {
	return fmt.Sprintf("strong symbol %q defined by %s and %s", e.Name, e.First.Label, e.Second.Label)
}

type Unresolved struct {
	Demands []Demand
}

func (e *Unresolved) Error() string {
	names := make([]string, len(e.Demands))
	for i, d := range e.Demands {
		names[i] = d.Name
	}
	return "unresolved symbols: " + strings.Join(names, ", ")
}

type solver struct {
	Plan
	demands      []Demand
	demandByName map[string]bool
	extracted    map[memberKey]bool
}

type memberKey struct {
	input int
	index int
}

func Resolve(inputs []Input, roots []string) (*Plan, error) {
	if len(inputs) == 0 || len(inputs) > MaxUnits {
		return nil, errors.New("expected between 1 and 4096 link inputs")
	}
	s := solver{
		Plan:         Plan{Definitions: make(map[string]Ref), Roots: append([]string(nil), roots...)},
		demandByName: make(map[string]bool),
		extracted:    make(map[memberKey]bool),
	}
	for _, root := range roots {
		if err := object.CheckName(root); err != nil {
			return nil, fmt.Errorf("root %q: %w", root, err)
		}
		s.require(Demand{Name: root})
	}
	for i, input := range inputs {
		if (input.Object == nil) == (input.Archive == nil) {
			return nil, fmt.Errorf("input %d must contain one object or archive", i)
		}
		if input.Object == nil {
			continue
		}
		label := input.Label
		if label == "" {
			label = input.Object.Name
		}
		if err := s.add(Unit{
			Object: input.Object, Origin: Origin{Input: i, Member: -1, Label: label},
		}); err != nil {
			return nil, err
		}
	}
	if err := s.close(inputs); err != nil {
		return nil, err
	}
	if missing := s.missing(); len(missing) > 0 {
		return nil, &Unresolved{Demands: missing}
	}
	return &s.Plan, nil
}

func (s *solver) require(d Demand) {
	if s.demandByName[d.Name] {
		return
	}
	s.demandByName[d.Name] = true
	s.demands = append(s.demands, d)
}

func (s *solver) add(unit Unit) error {
	if len(s.Units) >= MaxUnits {
		return fmt.Errorf("selected unit limit exceeded at %s", unit.Origin.Label)
	}
	if err := unit.Object.Validate(); err != nil {
		return fmt.Errorf("input %s: %w", unit.Origin.Label, err)
	}
	index := len(s.Units)
	o := unit.Object
	for _, i := range o.DefinedGlobals() {
		sym := o.Symbols[i]
		if old, found := s.Definitions[sym.Name]; found {
			prev := s.Units[old.Unit]
			bind := prev.Object.Symbols[old.Symbol].Binding
			if sym.Binding == object.Weak {
				continue
			}
			if bind == object.Strong {
				return &Conflict{Name: sym.Name, First: prev.Origin, Second: unit.Origin}
			}
		}
		s.Definitions[sym.Name] = Ref{Unit: index, Symbol: i}
	}
	s.Units = append(s.Units, unit)
	for _, r := range o.Relocations {
		sym := o.Symbols[r.Symbol]
		if sym.Binding == object.Strong && !sym.Defined() {
			s.require(Demand{Name: sym.Name, From: &Ref{Unit: index, Symbol: r.Symbol}})
		}
	}
	return nil
}

func (s *solver) missing() []Demand {
	var unresolved []Demand
	for _, d := range s.demands {
		if _, ok := s.Definitions[d.Name]; !ok {
			unresolved = append(unresolved, d)
		}
	}
	sort.Slice(unresolved, func(i, j int) bool {
		return unresolved[i].Name < unresolved[j].Name
	})
	return unresolved
}

type selection struct {
	memberKey
	demand Demand
}

func (s *solver) selectMember(inputs []Input) (selection, bool) {
	// Archive order wins over demand order. A new object can introduce an
	// earlier-library demand, so each successful step restarts the search.
	for i, input := range inputs {
		if input.Archive == nil {
			continue
		}
		for _, d := range s.demands {
			if _, bound := s.Definitions[d.Name]; bound {
				continue
			}
			for _, p := range input.Archive.Candidates(d.Name) {
				key := memberKey{input: i, index: p.Member}
				if !s.extracted[key] {
					return selection{memberKey: key, demand: d}, true
				}
			}
		}
	}
	return selection{}, false
}

func (s *solver) close(inputs []Input) error {
	for {
		selected, found := s.selectMember(inputs)
		if !found {
			return nil
		}
		input := inputs[selected.input]
		member, _ := input.Archive.Member(selected.index)
		label := input.Label
		if label == "" {
			label = input.Archive.Name()
		}
		origin := Origin{
			Input: selected.input, Member: selected.index,
			Label: fmt.Sprintf("%s(%s)", label, member.Name),
		}
		o, err := input.Archive.Extract(selected.index)
		if err != nil {
			return err
		}
		if err := s.add(Unit{Object: o, Origin: origin}); err != nil {
			return err
		}
		s.extracted[selected.memberKey] = true
		s.Extraction = append(s.Extraction, Extraction{
			Origin: origin, Demand: selected.demand, Unit: len(s.Units) - 1,
		})
	}
}

func (p *Plan) ResolveRef(ref Ref) (Ref, bool, error) {
	if ref.Unit < 0 || ref.Unit >= len(p.Units) {
		return Ref{}, false, fmt.Errorf("invalid unit reference %d", ref.Unit)
	}
	unit := p.Units[ref.Unit]
	if ref.Symbol < 0 || ref.Symbol >= len(unit.Object.Symbols) {
		return Ref{}, false, fmt.Errorf("invalid unit symbol index %d", ref.Symbol)
	}
	s := unit.Object.Symbols[ref.Symbol]
	if s.Binding == object.Local {
		return ref, true, nil
	}
	if target, ok := p.Definitions[s.Name]; ok {
		return target, true, nil
	}
	if s.Binding == object.Weak {
		return Ref{}, false, nil
	}
	return Ref{}, false, &Unresolved{Demands: []Demand{{Name: s.Name, From: &ref}}}
}

func (p *Plan) Symbol(ref Ref) object.Symbol {
	return p.Units[ref.Unit].Object.Symbols[ref.Symbol]
}

func (p *Plan) Globals() []string {
	out := make([]string, 0, len(p.Definitions))
	for name := range p.Definitions {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
