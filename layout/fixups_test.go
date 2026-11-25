package layout

import (
	"math"
	"testing"

	"linkparcel/object"
)

func TestEvaluateBoundaries(t *testing.T) {
	for _, c := range []struct {
		kind    object.RelocKind
		address uint64
		add     int64
		place   uint64
		want    uint64
		fail    bool
	}{
		{object.Abs32, 0xffffffff, 0, 0, 0xffffffff, false},
		{object.Abs32, 0xffffffff, 1, 0, 0, true},
		{object.Abs64, math.MaxUint64, 0, 0, math.MaxUint64, false},
		{object.Abs64, math.MaxUint64, 1, 0, 0, true},
		{object.Abs64, 0, -1, 0, 0, true},
		{object.PC32, 0x80000003, 0, 0, 0x7fffffff, false},
		{object.PC32, 0x80000004, 0, 0, 0, true},
		{object.PC32, 0, 0, 0x7ffffffc, 0x80000000, false},
		{object.PC32, 0, 0, 0x7ffffffd, 0, true},
		{object.PC32, math.MaxUint64, 1, math.MaxUint64 - 3, 0, false},
	} {
		got, err := Evaluate(c.kind, c.address, c.add, c.place)
		if (err != nil) != c.fail || !c.fail && got != c.want {
			t.Errorf("%+v: got %#x, %v", c, got, err)
		}
	}
}
