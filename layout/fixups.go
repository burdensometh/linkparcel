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
	case object.PC8:
		// The one-byte field is the final operand of a relaxed short branch,
		// so the displacement base is the address right after the field.
		var end big.Int
		end.SetUint64(place)
		end.Add(&end, big.NewInt(1))
		value.Sub(&value, &end)
		if value.IsInt64() {
			v := value.Int64()
			if v >= -128 && v <= 127 {
				return uint64(uint8(int8(v))), nil
			}
		}
	default:
		return 0, fmt.Errorf("unknown relocation %q", kind)
	}
	return 0, &RangeError{Kind: kind, Value: value.String()}
}

func Put(dst []byte, kind object.RelocKind, encoded uint64) error {
	switch kind {
	case object.PC8:
		if len(dst) < 1 || encoded > 0xff {
			return fmt.Errorf("invalid 8-bit relocation destination or value")
		}
		dst[0] = byte(encoded)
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
