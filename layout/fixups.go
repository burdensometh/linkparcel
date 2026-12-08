package layout

import (
	"encoding/binary"
	"fmt"
	"math/big"

	"linkparcel/object"
	"linkparcel/resolver"
)

type Patch struct {
	Placement int
	Offset    uint32
	Kind      object.RelocKind
	Target    *resolver.Ref
	Name      string
	Address   uint64
	Addend    int64
	Place     uint64
	Encoded   uint64
	// TargetPlacement and TargetOffset identify the exact selected definition
	// of the symbol this field references. TargetPlacement is -1 for an
	// unresolved weak reference, whose address stays zero under rebasing.
	// Identity rather than the old numeric target address keeps distinct
	// definitions that happened to share an original address separate after
	// the image is moved.
	TargetPlacement int
	TargetOffset    uint32
}

type RangeError struct {
	Kind  object.RelocKind
	Value string
}

func (e *RangeError) Error() string {
	return fmt.Sprintf("%s relocation result %s out of range", e.Kind, e.Value)
}

// Evaluate interprets the place as the address of the first field byte.
// PC-relative values are measured from the address immediately after the field.
func Evaluate(kind object.RelocKind, target uint64, addend int64, place uint64) (uint64, error) {
	var value big.Int
	value.SetUint64(target)
	value.Add(&value, big.NewInt(addend))
	switch kind {
	case object.Abs32:
		if value.Sign() >= 0 && value.BitLen() <= 32 {
			return value.Uint64(), nil
		}
	case object.Abs64:
		if value.IsUint64() {
			return value.Uint64(), nil
		}
	case object.PC32:
		var end big.Int
		end.SetUint64(place)
		end.Add(&end, big.NewInt(4))
		value.Sub(&value, &end)
		if value.IsInt64() {
			v := value.Int64()
			if v >= -(1<<31) && v < 1<<31 {
				return uint64(uint32(v)), nil
			}
		}
	default:
		return 0, fmt.Errorf("unknown relocation %q", kind)
	}
	return 0, &RangeError{Kind: kind, Value: value.String()}
}

func Put(dst []byte, kind object.RelocKind, encoded uint64) error {
	switch kind {
	case object.Abs32, object.PC32:
		if len(dst) < 4 || encoded > 0xffffffff {
			return fmt.Errorf("invalid 32-bit relocation destination or value")
		}
		binary.LittleEndian.PutUint32(dst, uint32(encoded))
	case object.Abs64:
		if len(dst) < 8 {
			return fmt.Errorf("invalid 64-bit relocation destination")
		}
		binary.LittleEndian.PutUint64(dst, encoded)
	default:
		return fmt.Errorf("unknown relocation %q", kind)
	}
	return nil
}

func (a *assignment) apply(plan *resolver.Plan) error {
	for index, unit := range plan.Units {
		for _, r := range unit.Object.Relocations {
			if len(a.Patches) >= MaxAppliedRelocations {
				return fmt.Errorf("applied relocation limit exceeded")
			}
			patch, err := a.buildPatch(plan, index, r)
			if err != nil {
				return fmt.Errorf("%s:%s+%#x against %q: %w",
					unit.Origin.Label, unit.Object.Sections[r.Section].Name, r.Offset,
					unit.Object.Symbols[r.Symbol].Name, err)
			}
			p := a.Placements[patch.Placement]
			if err := Put(p.Data[r.Offset:], r.Kind, patch.Encoded); err != nil {
				return err
			}
			a.Patches = append(a.Patches, patch)
		}
	}
	return nil
}

func (a *assignment) buildPatch(plan *resolver.Plan, unit int, r object.Relocation) (Patch, error) {
	ref := resolver.Ref{Unit: unit, Symbol: r.Symbol}
	target, found, err := plan.ResolveRef(ref)
	if err != nil {
		return Patch{}, err
	}
	index := a.bySection[SectionRef{Unit: unit, Section: r.Section}]
	p := a.Placements[index]
	patch := Patch{
		Placement: index, Offset: r.Offset, Kind: r.Kind, Name: plan.Symbol(ref).Name,
		Addend: r.Addend, Place: p.Address + uint64(r.Offset), TargetPlacement: -1,
	}
	if found {
		address, err := a.address(plan, target)
		if err != nil {
			return Patch{}, err
		}
		patch.Target = &target
		patch.Address = address.Address
		patch.TargetPlacement = address.Placement
		patch.TargetOffset = address.Offset
	}
	encoded, err := Evaluate(patch.Kind, patch.Address, patch.Addend, patch.Place)
	if err != nil {
		return Patch{}, err
	}
	patch.Encoded = encoded
	return patch, nil
}
