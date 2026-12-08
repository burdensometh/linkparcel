// Package shortenverify contains end-to-end checks for link-time branch
// shortening: boundary displacements, the relaxation fixpoint, mixed long and
// short encodings, audit/round-trip support and compatibility with images
// that only use the original long opcodes.
package shortenverify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"linkparcel"
	"linkparcel/image"
	"linkparcel/object"
	"linkparcel/resolver"
	"linkparcel/vm"
)

func linkSource(t *testing.T, src string) *image.Image {
	t.Helper()
	o, err := object.Assemble("verify", strings.NewReader(src))
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	i, err := linkparcel.Link([]resolver.Input{{Object: o}}, linkparcel.Options{})
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	return i
}

func fixupByName(i *image.Image, name string) []image.Fixup {
	var out []image.Fixup
	for _, f := range i.Fixups {
		if f.Name == name {
			out = append(out, f)
		}
	}
	return out
}

// A single forward jmp with K one-byte nops between it and its target has the
// same final short displacement K (the jump's own three saved bytes move its
// end and the target equally). Boundaries are +127 short and +128 long.
func TestForwardBoundary(t *testing.T) {
	for _, tc := range []struct {
		k         int
		wantShort bool
		wantEnc   uint64
	}{
		{127, true, 127},
		{128, false, 128},
	} {
		var b strings.Builder
		b.WriteString(".section .text code 1\n.global _start\n_start:\njmp target\n")
		for n := 0; n < tc.k; n++ {
			b.WriteString("nop\n")
		}
		b.WriteString("target:\nhalt\n")
		i := linkSource(t, b.String())
		fs := fixupByName(i, "target")
		if len(fs) != 1 {
			t.Fatalf("K=%d: expected one target fixup, got %+v", tc.k, fs)
		}
		f := fs[0]
		seg := i.Segments[f.Segment]
		if tc.wantShort {
			if f.Kind != object.PC8 || f.Encoded != tc.wantEnc {
				t.Fatalf("K=%d: want pc8 encoded %d, got %s %#x", tc.k, tc.wantEnc, f.Kind, f.Encoded)
			}
			if seg.Data[0] != byte(object.JmpShort) || seg.Data[1] != byte(tc.wantEnc) {
				t.Fatalf("K=%d: short bytes wrong: %x", tc.k, seg.Data[:4])
			}
			if int(seg.Size) != len(seg.Data) || seg.Size != uint32(5+tc.k+1-3) {
				t.Fatalf("K=%d: segment size %d data %d", tc.k, seg.Size, len(seg.Data))
			}
		} else {
			if f.Kind != object.PC32 || f.Encoded != tc.wantEnc {
				t.Fatalf("K=%d: want pc32 encoded %d, got %s %#x", tc.k, tc.wantEnc, f.Kind, f.Encoded)
			}
			if seg.Data[0] != byte(object.Jmp) {
				t.Fatalf("K=%d: expected long jmp opcode, got %#x", tc.k, seg.Data[0])
			}
			if got := binary.LittleEndian.Uint32(seg.Data[1:5]); got != uint32(tc.wantEnc) {
				t.Fatalf("K=%d: stored displacement %#x", tc.k, got)
			}
			if seg.Size != uint32(5+tc.k+1) {
				t.Fatalf("K=%d: long segment size %d", tc.k, seg.Size)
			}
		}
		var dis strings.Builder
		if err := object.Disassemble(&dis, seg.Address, seg.Data); err != nil {
			t.Fatalf("disassemble K=%d: %v", tc.k, err)
		}
		if !strings.Contains(dis.String(), "jmp") {
			t.Fatalf("K=%d: disassembly missing jmp:\n%s", tc.k, dis.String())
		}
	}
}

// A single backward jmp over K nops has final short displacement -(K+2): the
// target stays put while the short instruction end is two bytes after start.
// -128 fits (K=126); -129 does not (K=127).
func TestBackwardBoundary(t *testing.T) {
	for _, tc := range []struct {
		k         int
		wantShort bool
	}{
		{126, true},  // d = -128
		{127, false}, // d = -129
	} {
		var b strings.Builder
		b.WriteString(".section .text code 1\n.global _start\n_start:\nback:\n")
		for n := 0; n < tc.k; n++ {
			b.WriteString("nop\n")
		}
		b.WriteString("jmp back\n")
		i := linkSource(t, b.String())
		fs := fixupByName(i, "back")
		if len(fs) != 1 {
			t.Fatalf("K=%d: %+v", tc.k, fs)
		}
		f := fs[0]
		seg := i.Segments[f.Segment]
		if tc.wantShort {
			if f.Kind != object.PC8 || f.Encoded != uint64(0x80) {
				t.Fatalf("K=%d: want pc8 byte 0x80, got %s %#x", tc.k, f.Kind, f.Encoded)
			}
			// The branch starts after K one-byte nops and nothing precedes it.
			if seg.Data[tc.k] != byte(object.JmpShort) || seg.Data[tc.k+1] != 0x80 {
				t.Fatalf("K=%d: short branch bytes at %d wrong: %x", tc.k, tc.k, seg.Data[tc.k:tc.k+2])
			}
		} else {
			if f.Kind != object.PC32 {
				t.Fatalf("K=%d: expected long pc32, got %s", tc.k, f.Kind)
			}
			if seg.Data[tc.k] != byte(object.Jmp) {
				t.Fatalf("K=%d: expected long opcode at %d, got %#x", tc.k, tc.k, seg.Data[tc.k])
			}
		}
	}
}

// The outer forward jmp is initially out of short range (all-long distance
// F+5N). Each of N inner zero-displacement jumps shortens and moves the outer
// target closer by three bytes. The linker must keep relaxing until the outer
// jump itself becomes reachable; at the exact threshold d=128 it must stay long.
func TestCascadeFixpoint(t *testing.T) {
	// Layout: outer jmp (5) + F filler nops + N inner blocks of (jmp 5 + nop 1)
	// + far halt. After all N inner jumps shorten, the outer short displacement
	// is F + 3N (each inner shortening closes the outer distance by three).
	cases := []struct {
		name         string
		filler       int
		inner        int
		wantOuter    object.RelocKind
		wantOuterEnc uint64
		wantShorts   int
	}{
		// F + 3N = 50 + 75 = 125 -> outer crosses into short range. The
		// all-long outer distance was F + 6N = 200, so cascading is required.
		{"cascade-crosses", 50, 25, object.PC8, 125, 26},
		// F + 3N = 53 + 75 = 128 -> outer remains long (int8 max is 127);
		// its final PC32 value is exactly 128.
		{"threshold-128", 53, 25, object.PC32, 128, 25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString(".section .text code 1\n.global _start\n_start:\njmp far\n")
			for n := 0; n < tc.filler; n++ {
				b.WriteString("nop\n")
			}
			for n := 0; n < tc.inner; n++ {
				b.WriteString("jmp lk")
				b.WriteString(string(rune('a' + n%26)))
				b.WriteString("\nlk")
				b.WriteString(string(rune('a' + n%26)))
				b.WriteString(":\nnop\n")
			}
			b.WriteString("far:\nhalt\n")
			i := linkSource(t, b.String())
			outer := fixupByName(i, "far")
			if len(outer) != 1 {
				t.Fatalf("outer fixups %+v", outer)
			}
			if outer[0].Kind != tc.wantOuter || outer[0].Encoded != tc.wantOuterEnc {
				t.Fatalf("outer: want %s %#x, got %s %#x", tc.wantOuter, tc.wantOuterEnc,
					outer[0].Kind, outer[0].Encoded)
			}
			pc8 := 0
			for _, f := range i.Fixups {
				if f.Kind == object.PC8 {
					pc8++
				}
			}
			if pc8 != tc.wantShorts {
				t.Fatalf("pc8 fixups = %d, want %d (all branches: %+v)", pc8, tc.wantShorts, i.Fixups)
			}
			// The image must load and the outer jmp must reach halt.
			m, err := vm.Load(i, vm.Options{})
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			r, err := m.Run(context.Background(), vm.RunOptions{Budget: 1000})
			if err != nil || r.Reason != vm.StoppedHalted || r.State.Steps != 2 {
				t.Fatalf("run %+v err=%v", r, err)
			}
			// Encode/decode round trip must preserve the shortened image.
			wire, err := image.Encode(i)
			if err != nil {
				t.Fatal(err)
			}
			reloaded, err := image.Decode(wire)
			if err != nil {
				t.Fatalf("decode round trip: %v", err)
			}
			wire2, err := image.Encode(reloaded)
			if err != nil || !bytes.Equal(wire, wire2) {
				t.Fatalf("round trip differs: %v", err)
			}
		})
	}
}

// One image contains a shortened conditional loop and a far long jump over a
// large filler block; both encodings must execute and the final store must land.
func TestMixedLongAndShortExecutes(t *testing.T) {
	var b strings.Builder
	b.WriteString(`
.section .text code 1
.global _start
_start:
movi r0, 3
movi r1, 0
movi r2, 1
loop:
add r1, r0
sub r0, r2
jnz r0, loop
movi r3, result
store64 r3, r1
jmp done
`)
	for n := 0; n < 200; n++ {
		b.WriteString("nop\n")
	}
	b.WriteString(`done:
halt
.section .bss bss 8
.global result
result:
.zero 8
.size result 8
`)
	i := linkSource(t, b.String())
	var hasShort, hasLongBranch bool
	for _, f := range i.Fixups {
		switch {
		case f.Kind == object.PC8 && f.Name == "loop":
			hasShort = true
		case f.Kind == object.PC32 && f.Name == "done":
			hasLongBranch = true
		}
	}
	if !hasShort || !hasLongBranch {
		t.Fatalf("expected mixed short loop and long done jump, fixups: %+v", i.Fixups)
	}
	report, err := linkparcel.Audit(i, []resolver.Input{{Object: mustAssemble(t, b.String())}}, linkparcel.Options{})
	if err != nil || !report.OK() {
		t.Fatalf("audit %+v err=%v", report, err)
	}
	m, err := vm.Load(i, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Run(context.Background(), vm.RunOptions{Budget: 10000})
	if err != nil || r.Reason != vm.StoppedHalted {
		t.Fatalf("run %+v err=%v", r, err)
	}
	if r.State.Registers[1] != 6 {
		t.Fatalf("sum r1 = %d, want 6", r.State.Registers[1])
	}
	res, ok := i.Export("result")
	if !ok {
		t.Fatal("result export missing")
	}
	mem, err := m.Read(res.Address, 8)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint64(mem) != 6 {
		t.Fatalf("result memory = %d", binary.LittleEndian.Uint64(mem))
	}
}

func mustAssemble(t *testing.T, src string) *object.Object {
	t.Helper()
	o, err := object.Assemble("verify", strings.NewReader(src))
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	return o
}

// A hand-built image using only the original long opcodes and PC32 fixups
// must decode, disassemble and run exactly as a baseline-produced image would.
func TestLegacyLongOnlyImageReopens(t *testing.T) {
	code := []byte{
		byte(object.Jmp), 0xfb, 0xff, 0xff, 0xff, // jmp -5 -> 0x1000 (field at +1)
		byte(object.Halt),
	}
	digest := sha256.Sum256(code)
	img := &image.Image{Manifest: image.Manifest{
		Base: 0x1000, End: 0x1006, Entry: 0x1000, EntrySymbol: "_start",
		Units: []resolver.Origin{{Input: 0, Member: -1, Label: "legacy"}},
		Segments: []image.Segment{{
			Unit: 0, Section: 0, Name: ".text", Kind: object.Code, Align: 1,
			Address: 0x1000, Size: 6, FileSize: 6, Digest: hex.EncodeToString(digest[:]),
			Data: code,
		}},
		Exports: []image.Export{{
			Name: "_start", Binding: object.Strong, Address: 0x1000, Segment: 0, Offset: 0,
		}},
		Fixups: []image.Fixup{{
			Segment: 0, Offset: 1, Kind: object.PC32, Name: "_start",
			Target: 0x1000, Addend: 0, Place: 0x1001, Encoded: 0xfffffffb,
		}},
	}}
	if err := img.Validate(); err != nil {
		t.Fatalf("legacy image validate: %v", err)
	}
	wire, err := image.Encode(img)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := image.Decode(wire)
	if err != nil {
		t.Fatalf("reopen legacy image: %v", err)
	}
	var dis strings.Builder
	if err := object.Disassemble(&dis, reopened.Segments[0].Address, reopened.Segments[0].Data); err != nil {
		t.Fatalf("disassemble legacy: %v", err)
	}
	if !strings.Contains(dis.String(), "jmp -5") {
		t.Fatalf("legacy disassembly wrong:\n%s", dis.String())
	}
	m, err := vm.Load(reopened, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Run(context.Background(), vm.RunOptions{Budget: 4})
	if err != nil {
		t.Fatalf("run legacy: %v", err)
	}
	if r.Reason != vm.StoppedBudget || r.State.Steps != 4 || r.State.PC != 0x1000 {
		t.Fatalf("legacy loop run %+v", r)
	}
}
