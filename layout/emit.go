package layout

import (
	"fmt"

	"linkparcel/object"
	"linkparcel/resolver"
)

// emitPlacement builds the final compacted bytes of one section and records
// one Patch per source relocation. Shortened branches are emitted with their
// short opcode and one signed displacement byte; every other byte is copied in
// source order and relocation fields are rewritten at their final offsets.
func emitPlacement(
	plan *resolver.Plan,
	placementIndex int,
	pl *Placement,
	gs *geomSection,
	g *geometry,
	branchByReloc map[[2]int]*branch,
	short []bool,
	patches map[[2]int]Patch,
) ([]byte, error) {
	ui, si := pl.Ref.Unit, pl.Ref.Section
	unit := plan.Units[ui]
	o := unit.Object
	src := o.Sections[si]
	base := gs.base

	byStart := make(map[uint32]*branch, len(gs.branches))
	for _, b := range gs.branches {
		byStart[b.start] = b
	}

	out := make([]byte, 0, gs.size)
	var srcOff uint32
	for srcOff < uint32(len(src.Data)) {
		ins, err := object.DecodeInstruction(src.Data[srcOff:])
		if err != nil {
			// Undecodable byte (for example inline data in a code section):
			// preserve it exactly and resync at the next byte.
			out = append(out, src.Data[srcOff])
			srcOff++
			continue
		}
		if b, isBranch := byStart[srcOff]; isBranch {
			if short[b.order] {
				encoded, ok := g.branchShortEncoded(plan, b)
				if !ok {
					return nil, fmt.Errorf("%s:%s: shortened branch at +%#x has no valid 8-bit displacement",
						unit.Origin.Label, src.Name, b.start)
				}
				targetAddress, terr := g.branchTargetAddress(plan, b)
				if terr != nil {
					return nil, terr
				}
				out = append(out, byte(b.spec.short))
				if b.spec.hasReg {
					out = append(out, src.Data[srcOff+b.spec.regAt])
				}
				fieldOffset := uint32(len(out))
				out = append(out, encoded)
				patch := Patch{
					Placement: placementIndex, Offset: fieldOffset, Kind: object.PC8,
					Name: b.name, Addend: b.addend, Address: targetAddress,
					Place: base + uint64(fieldOffset), Encoded: uint64(encoded),
				}
				if b.bound {
					target := b.target
					patch.Target = &target
				}
				patches[[2]int{ui, b.reloc}] = patch
				srcOff += b.spec.longLen
				continue
			}
			// Kept long: copy the complete original instruction, including its
			// four-byte displacement field; the relocation pass rewrites it.
			out = append(out, src.Data[srcOff:srcOff+b.spec.longLen]...)
			srcOff += b.spec.longLen
			continue
		}
		out = append(out, src.Data[srcOff:srcOff+uint32(ins.Length)]...)
		srcOff += uint32(ins.Length)
	}

	for ri, r := range o.Relocations {
		if r.Section != si {
			continue
		}
		if b := branchByReloc[[2]int{ui, ri}]; b != nil && short[b.order] {
			// The short patch and byte were emitted while walking instructions.
			continue
		}
		fieldOffset := gs.remap(r.Offset)
		ref := resolver.Ref{Unit: ui, Symbol: r.Symbol}
		target, found, err := plan.ResolveRef(ref)
		if err != nil {
			return nil, fmt.Errorf("%s:%s+%#x against %q: %w",
				unit.Origin.Label, src.Name, r.Offset, o.Symbols[r.Symbol].Name, err)
		}
		var address uint64
		var targetRef *resolver.Ref
		if found {
			address, err = g.refAddress(plan, target)
			if err != nil {
				return nil, fmt.Errorf("%s:%s+%#x against %q: %w",
					unit.Origin.Label, src.Name, r.Offset, o.Symbols[r.Symbol].Name, err)
			}
			targetRef = &target
		}
		place := base + uint64(fieldOffset)
		encoded, err := Evaluate(r.Kind, address, r.Addend, place)
		if err != nil {
			return nil, fmt.Errorf("%s:%s+%#x against %q: %w",
				unit.Origin.Label, src.Name, r.Offset, o.Symbols[r.Symbol].Name, err)
		}
		if int(fieldOffset)+int(r.Kind.Width()) > len(out) {
			return nil, fmt.Errorf("%s:%s relocation at final offset %#x overruns linked bytes",
				unit.Origin.Label, src.Name, fieldOffset)
		}
		if err := Put(out[fieldOffset:], r.Kind, encoded); err != nil {
			return nil, fmt.Errorf("%s:%s+%#x: %w", unit.Origin.Label, src.Name, r.Offset, err)
		}
		patches[[2]int{ui, ri}] = Patch{
			Placement: placementIndex, Offset: fieldOffset, Kind: r.Kind, Target: targetRef,
			Name: o.Symbols[r.Symbol].Name, Addend: r.Addend, Address: address,
			Place: place, Encoded: encoded,
		}
	}

	if uint32(len(out)) != gs.size {
		return nil, fmt.Errorf("%s:%s final size %d disagrees with relaxed layout size %d",
			unit.Origin.Label, src.Name, len(out), gs.size)
	}
	return out, nil
}
