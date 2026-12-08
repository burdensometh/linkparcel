package layout

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"linkparcel/object"
	"linkparcel/resolver"
)

const (
	DefaultBase           = 0x1000
	DefaultMaxSpan        = 64 << 20
	DefaultMaxBytes       = 128 << 20
	MaxPlacements         = 32768
	MaxAppliedRelocations = 1 << 20
)

type Options struct {
	Base                uint64
	MaxSpan             uint64
	MaxInitializedBytes uint64
	KindBase            map[object.Kind]uint64
}

type SectionRef struct {
	Unit    int `json:"unit"`
	Section int `json:"section"`
}

type Placement struct {
	Ref       SectionRef
	Name      string
	Kind      object.Kind
	Alignment uint32
	Address   uint64
	Size      uint32
	Data      []byte
}

type Address struct {
	Name       string
	Definition resolver.Ref
	Placement  int
	Address    uint64
	Offset     uint32
	Size       uint32
	Binding    object.Binding
}

type Result struct {
	Base       uint64
	End        uint64
	Placements []Placement
	Globals    []Address
	Patches    []Patch
}

type assignment struct {
	*Result
	bySection map[SectionRef]int
}

var order = [...]object.Kind{object.Code, object.ROData, object.Data, object.BSS}

func Build(plan *resolver.Plan, options Options) (*Result, error) {
	if plan == nil {
		return nil, errors.New("nil resolution plan")
	}
	if options.MaxSpan == 0 {
		options.MaxSpan = DefaultMaxSpan
	}
	if options.MaxInitializedBytes == 0 {
		options.MaxInitializedBytes = DefaultMaxBytes
	}
	for kind := range options.KindBase {
		if !kind.Valid() {
			return nil, fmt.Errorf("unknown placement kind %q", kind)
		}
	}
	a := &assignment{
		Result:    &Result{Base: options.Base, End: options.Base},
		bySection: make(map[SectionRef]int),
	}
	if err := a.place(plan, options); err != nil {
		return nil, err
	}
	for _, name := range plan.Globals() {
		ref := plan.Definitions[name]
		if !exportLive(plan, ref) {
			continue
		}
		address, err := a.address(plan, ref)
		if err != nil {
			return nil, err
		}
		a.Globals = append(a.Globals, address)
	}
	if err := a.apply(plan); err != nil {
		return nil, err
	}
	return a.Result, nil
}

// sectionLive reports whether a unit section is placed. A nil liveness mask
// means pruning is disabled and every section is live.
func sectionLive(plan *resolver.Plan, ref SectionRef) bool {
	if plan.Live == nil {
		return true
	}
	return plan.Live[resolver.SectionRef{Unit: ref.Unit, Section: ref.Section}]
}

// exportLive reports whether the winning definition of a global name lies in a
// retained section. Exports rooted in pruned sections are omitted from the
// image even though the symbol still participates in resolution.
func exportLive(plan *resolver.Plan, ref resolver.Ref) bool {
	if plan.Live == nil {
		return true
	}
	sym := plan.Symbol(ref)
	return plan.Live[resolver.SectionRef{Unit: ref.Unit, Section: sym.Section}]
}

func (a *assignment) place(plan *resolver.Plan, options Options) error {
	total := uint64(0)
	for _, kind := range order {
		start := a.End
		if requested, ok := options.KindBase[kind]; ok {
			if requested < a.End {
				return fmt.Errorf("%s base %#x precedes layout end %#x", kind, requested, a.End)
			}
			start = requested
		}
		first := true
		for ui, unit := range plan.Units {
			for si, section := range unit.Object.Sections {
				if section.Kind != kind {
					continue
				}
				ref := SectionRef{Unit: ui, Section: si}
				if !sectionLive(plan, ref) {
					continue
				}
				total += uint64(len(section.Data))
				if total > options.MaxInitializedBytes {
					return errors.New("initialized image byte limit exceeded")
				}
				if first {
					a.End = start
					first = false
				}
				if err := a.placeSection(ref, section, options.MaxSpan); err != nil {
					return fmt.Errorf("%s:%s: %w", unit.Origin.Label, section.Name, err)
				}
			}
		}
	}
	return nil
}

func (a *assignment) placeSection(ref SectionRef, section object.Section, maxSpan uint64) error {
	if len(a.Placements) >= MaxPlacements {
		return errors.New("section placement limit exceeded")
	}
	address, err := object.Align(a.End, section.Align)
	if err != nil {
		return err
	}
	if uint64(section.Size) > math.MaxUint64-address {
		return errors.New("section end overflows address space")
	}
	end := address + uint64(section.Size)
	if end-a.Base > maxSpan {
		return fmt.Errorf("end %#x exceeds span %d from base %#x", end, maxSpan, a.Base)
	}
	a.bySection[ref] = len(a.Placements)
	a.Placements = append(a.Placements, Placement{
		Ref: ref, Name: section.Name, Kind: section.Kind,
		Alignment: section.Align, Address: address, Size: section.Size, Data: bytes.Clone(section.Data),
	})
	a.End = end
	return nil
}

func (a *assignment) address(plan *resolver.Plan, ref resolver.Ref) (Address, error) {
	s := plan.Symbol(ref)
	index, ok := a.bySection[SectionRef{Unit: ref.Unit, Section: s.Section}]
	if !ok {
		return Address{}, fmt.Errorf("symbol %q lacks placed section", s.Name)
	}
	p := a.Placements[index]
	return Address{
		Name: s.Name, Definition: ref, Placement: index,
		Address: p.Address + uint64(s.Offset), Offset: s.Offset,
		Size: s.Size, Binding: s.Binding,
	}, nil
}
