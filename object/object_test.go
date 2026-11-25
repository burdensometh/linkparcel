package object

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestAssembleForwardLocalAndExtern(t *testing.T) {
	o, err := Assemble("unit", strings.NewReader(`
.section .text code 4
.global start
start:
jmp later
movi r0, external+4
later:
halt
`))
	if err != nil {
		t.Fatal(err)
	}
	if o.Symbols[1].Binding != Local || o.Symbols[1].Offset != 15 ||
		o.Symbols[2].Defined() || o.Relocations[1].Addend != 4 {
		t.Fatalf("symbols %+v relocations %+v", o.Symbols, o.Relocations)
	}
	p, err := Encode(o)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Encode(decoded)
	if err != nil || !bytes.Equal(p, again) {
		t.Fatalf("round trip %v", err)
	}
	for n := range p {
		if _, err := Decode(p[:n]); err == nil {
			t.Fatalf("accepted truncation at %d", n)
		}
	}
	broken := bytes.Clone(p)
	binary.LittleEndian.PutUint32(broken[4:], 1)
	if _, err := Decode(broken); err == nil {
		t.Fatal("accepted string lookup inside identifier")
	}
}

func TestOverlappingRelocationsAreRejected(t *testing.T) {
	o := &Object{
		Name:     "overlap",
		Sections: []Section{{Name: "data", Kind: Data, Align: 1, Size: 8, Data: make([]byte, 8)}},
		Symbols:  []Symbol{{Name: "x", Binding: Local, Section: 0}},
		Relocations: []Relocation{
			{Kind: Abs64, Section: 0, Symbol: 0},
			{Kind: Abs32, Section: 0, Offset: 4, Symbol: 0},
		},
	}
	if _, err := Encode(o); err == nil || !strings.Contains(err.Error(), "overlapping") {
		t.Fatalf("wrong failure %v", err)
	}
}
