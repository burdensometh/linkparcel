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
	// The long layout is placed first: it validates section order, alignment,
	// span and byte limits and supplies the stable placement identities.
	if err := a.place(plan, options); err != nil {
		return nil, err
	}
	branches, branchByReloc, err := discoverBranches(plan, a)
	if err != nil {
		return nil, err
	}
	short, geo, err := relaxBranches(plan, options, branches)
	if err != nil {
		return nil, err
	}

	patches := make(map[[2]int]Patch)
	for pi := range a.Placements {
		pl := &a.Placements[pi]
		gs, gerr := geo.sectionFor(pl.Ref)
		if gerr != nil {
			return nil, gerr
		}
		pl.Address = gs.base
		pl.Size = gs.size
		if pl.Kind == object.BSS {
			// BSS carries no payload and never contains branches.
			pl.Data = nil
			continue
		}
		data, eerr := emitPlacement(plan, pi, pl, gs, geo, branchByReloc, short, patches)
		if eerr != nil {
			return nil, eerr
		}
		pl.Data = data
	}

	for _, name := range plan.Globals() {
		ref := plan.Definitions[name]
		s := plan.Symbol(ref)
		pi, ok := a.bySection[SectionRef{Unit: ref.Unit, Section: s.Section}]
		if !ok {
			return nil, fmt.Errorf("symbol %q lacks placed section", name)
		}
		gs, err := geo.sectionFor(SectionRef{Unit: ref.Unit, Section: s.Section})
		if err != nil {
			return nil, err
		}
		finalOffset := gs.remap(s.Offset)
		a.Globals = append(a.Globals, Address{
			Name: name, Definition: ref, Placement: pi,
			Address: gs.base + uint64(finalOffset), Offset: finalOffset,
			Size: s.Size, Binding: s.Binding,
		})
	}

	// Emit patches in the source relocation order used by the original linker.
	for ui, unit := range plan.Units {
		for ri := range unit.Object.Relocations {
			patch, ok := patches[[2]int{ui, ri}]
			if !ok {
				return nil, fmt.Errorf("internal: missing applied patch unit %d relocation %d", ui, ri)
			}
			if len(a.Patches) >= MaxAppliedRelocations {
				return nil, fmt.Errorf("applied relocation limit exceeded")
			}
			a.Patches = append(a.Patches, patch)
		}
	}
	a.End = geo.end
	return a.Result, nil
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
				total += uint64(len(section.Data))
				if total > options.MaxInitializedBytes {
					return errors.New("initialized image byte limit exceeded")
				}
				if first {
					a.End = start
					first = false
				}
				ref := SectionRef{Unit: ui, Section: si}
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
