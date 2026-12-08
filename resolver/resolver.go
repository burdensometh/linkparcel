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

// SectionRef identifies one section of one selected unit. The same identity
// is used by the layout and audit packages.
type SectionRef struct {
	Unit    int `json:"unit"`
	Section int `json:"section"`
}

// ResolveOptions controls symbol resolution and archive selection.
type ResolveOptions struct {
	// Prune enables section-level liveness analysis. Roots are the entry
	// symbol and every explicitly required export; relocations in live
	// sections recursively keep the sections defining their targets and the
	// archive members needed to satisfy strong demands. When false every
	// section of every selected unit is retained, preserving the legacy
	// whole-unit link behavior.
	Prune bool
}

type Plan struct {
	Units       []Unit
	Definitions map[string]Ref
	Extraction  []Extraction
	Roots       []string
	// Live is the set of retained sections when pruning is enabled. A nil
	// map means all sections are live (pruning disabled).
	Live map[SectionRef]bool `json:"-"`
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

// Resolve performs resolution and archive closure. With no extra argument it
// uses the legacy whole-unit behavior: every section of every explicit object
// is active and every strong undefined demand is closed. A trailing
// prune=true enables section-level liveness analysis (see ResolveOptions).
// The variadic form keeps callers written against either spelling working.
func Resolve(inputs []Input, roots []string, prune ...bool) (*Plan, error) {
	options := ResolveOptions{}
	if len(prune) > 0 {
		options.Prune = prune[0]
	}
	return ResolveWithOptions(inputs, roots, options)
}

// ResolvePruned resolves inputs with section-level pruning enabled. It is a
// convenience wrapper around ResolveWithOptions.
func ResolvePruned(inputs []Input, roots []string) (*Plan, error) {
	return ResolveWithOptions(inputs, roots, ResolveOptions{Prune: true})
}

func ResolveWithOptions(inputs []Input, roots []string, options ResolveOptions) (*Plan, error) {
	if len(inputs) == 0 || len(inputs) > MaxUnits {
		return nil, errors.New("expected between 1 and 4096 link inputs")
	}
	s := solver{
		Plan:         Plan{Definitions: make(map[string]Ref), Roots: append([]string(nil), roots...)},
		demandByName: make(map[string]bool),
		extracted:    make(map[memberKey]bool),
	}
	if options.Prune {
		s.Plan.Live = make(map[SectionRef]bool)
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
	if options.Prune {
		if err := s.closePruned(inputs); err != nil {
			return nil, err
		}
		if missing := s.liveMissing(); len(missing) > 0 {
			return nil, &Unresolved{Demands: missing}
		}
	} else {
		if err := s.close(inputs); err != nil {
			return nil, err
		}
		if missing := s.missing(); len(missing) > 0 {
			return nil, &Unresolved{Demands: missing}
		}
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

// selectFrom applies the fixed search order: archives in input order, active
// demands in the supplied discovery order and member indexes in archive order.
// A satisfied name and an already extracted member are skipped.
func (s *solver) selectFrom(inputs []Input, demands []Demand) (selection, bool) {
	for i, input := range inputs {
		if input.Archive == nil {
			continue
		}
		for _, d := range demands {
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

func (s *solver) selectMember(inputs []Input) (selection, bool) {
	return s.selectFrom(inputs, s.demands)
}

// extractSelected pulls one archive member into the unit set and records the
// extraction event. Member extraction is whole-unit; section liveness is
// decided afterwards by liveness analysis.
func (s *solver) extractSelected(inputs []Input, selected selection) error {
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
	return nil
}

func (s *solver) close(inputs []Input) error {
	for {
		selected, found := s.selectMember(inputs)
		if !found {
			return nil
		}
		if err := s.extractSelected(inputs, selected); err != nil {
			return err
		}
	}
}

// liveness computes the fixed point of reachable sections over the currently
// selected units. Roots are the entry and explicitly required symbol names;
// every relocation in a live section reaches the defining section of the
// symbol it references (following the same strong/weak winner selection as
// ResolveRef). An unresolved strong symbol has no section to reach yet; the
// extraction loop turns it into an archive demand. An unresolved weak symbol
// is intentionally inert.
func (s *solver) liveness() map[SectionRef]bool {
	live := make(map[SectionRef]bool)
	var queue []SectionRef
	mark := func(ref SectionRef) {
		if !live[ref] {
			live[ref] = true
			queue = append(queue, ref)
		}
	}
	for _, root := range s.Plan.Roots {
		if target, ok := s.Definitions[root]; ok {
			s.markDefinition(target, mark)
		}
	}
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		unit := s.Units[ref.Unit]
		for _, r := range unit.Object.Relocations {
			if r.Section != ref.Section {
				continue
			}
			sym := unit.Object.Symbols[r.Symbol]
			if sym.Binding == object.Local {
				if sym.Defined() {
					mark(SectionRef{Unit: ref.Unit, Section: sym.Section})
				}
				continue
			}
			if target, ok := s.Definitions[sym.Name]; ok {
				s.markDefinition(target, mark)
			}
		}
	}
	return live
}

func (s *solver) markDefinition(ref Ref, mark func(SectionRef)) {
	if ref.Unit < 0 || ref.Unit >= len(s.Units) {
		return
	}
	sym := s.Units[ref.Unit].Object.Symbols[ref.Symbol]
	if sym.Defined() {
		mark(SectionRef{Unit: ref.Unit, Section: sym.Section})
	}
}

// activeDemands returns the ordered, de-duplicated strong demands that originate
// from roots or from relocations inside live sections. Order matches the
// legacy discovery order: roots first, then units in selection order and
// relocations in table order.
func (s *solver) activeDemands(live map[SectionRef]bool) []Demand {
	var demands []Demand
	seen := make(map[string]bool)
	add := func(d Demand) {
		if _, bound := s.Definitions[d.Name]; bound || seen[d.Name] {
			return
		}
		seen[d.Name] = true
		demands = append(demands, d)
	}
	for _, root := range s.Plan.Roots {
		add(Demand{Name: root})
	}
	for ui, unit := range s.Plan.Units {
		for _, r := range unit.Object.Relocations {
			if !live[SectionRef{Unit: ui, Section: r.Section}] {
				continue
			}
			sym := unit.Object.Symbols[r.Symbol]
			if sym.Binding != object.Strong || sym.Defined() {
				continue
			}
			add(Demand{Name: sym.Name, From: &Ref{Unit: ui, Symbol: r.Symbol}})
		}
	}
	return demands
}

// closePruned drives extraction from live demands only. Each extraction adds a
// whole member; liveness is then recomputed so the new member's sections are
// judged individually and the search restarts with the updated closure.
func (s *solver) closePruned(inputs []Input) error {
	for {
		live := s.liveness()
		demands := s.activeDemands(live)
		selected, found := s.selectFrom(inputs, demands)
		if !found {
			s.Plan.Live = live
			return nil
		}
		if err := s.extractSelected(inputs, selected); err != nil {
			return err
		}
	}
}

// liveMissing reports unresolved strong demands that are still reachable from
// live sections after the pruned closure settles. Dead-section demands never
// reach this list.
func (s *solver) liveMissing() []Demand {
	missing := s.activeDemands(s.Plan.Live)
	sort.Slice(missing, func(i, j int) bool {
		return missing[i].Name < missing[j].Name
	})
	return missing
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
