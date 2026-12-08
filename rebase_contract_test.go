package linkparcel_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"testing"

	"linkparcel"
	"linkparcel/image"
	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
	"linkparcel/vm"
)

// rbDemoMaterialized loads the file-backed demo recipe from testdata/demo.
func rbDemoMaterialized(t *testing.T) linkparcel.Materialized {
	t.Helper()
	f, err := os.Open("testdata/demo/recipe.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := linkparcel.ReadRecipe(f)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Materialize(os.DirFS("testdata/demo"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func rbAssemble(t *testing.T, name, source string) *object.Object {
	t.Helper()
	o, err := object.Assemble(name, strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func rbWire(t *testing.T, i *image.Image) []byte {
	t.Helper()
	b, err := image.Encode(i)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return b
}

func rbRunMachine(t *testing.T, i *image.Image, options vm.Options) (*vm.Machine, vm.Result) {
	t.Helper()
	m, err := vm.Load(i, options)
	if err != nil {
		t.Fatalf("vm.Load: %v", err)
	}
	result, err := m.Run(context.Background(), vm.RunOptions{TraceLimit: 64})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return m, result
}

func rbReadU64(t *testing.T, m *vm.Machine, address uint64) uint64 {
	t.Helper()
	b, err := m.Read(address, 8)
	if err != nil {
		t.Fatalf("read %#x: %v", address, err)
	}
	return binary.LittleEndian.Uint64(b)
}

// TestRebaseContractDemoAtNewBases checks the full contract on the recipe
// fixture: alignment rearrangement, updated entry/exports/fields, correct
// execution at the new base, the unresolved weak staying zero, and
// non-mutation of the original image.
func TestRebaseContractDemoAtNewBases(t *testing.T) {
	m := rbDemoMaterialized(t)
	original, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	originalWire := rbWire(t, original)
	originalResult, ok := original.Export("result")
	if !ok {
		t.Fatal("result export missing")
	}
	if originalResult.Address != 0x1068 {
		t.Fatalf("original result address %#x", originalResult.Address)
	}
	if len(original.Rebase) != len(original.Fixups) || len(original.Rebase) != 5 {
		t.Fatalf("rebase table %d records for %d fixups", len(original.Rebase), len(original.Fixups))
	}

	for _, base := range []uint64{0x20000, 0x2001} {
		rb, err := linkparcel.Rebase(original, base)
		if err != nil {
			t.Fatalf("Rebase(%#x): %v", base, err)
		}
		if rb.Base != base {
			t.Errorf("base manifest = %#x, want %#x", rb.Base, base)
		}
		wantAddresses, wantEnd, err := image.LayoutAddresses(rb.Segments, base)
		if err != nil {
			t.Fatal(err)
		}
		for n, s := range rb.Segments {
			if s.Address != wantAddresses[n] || s.Address%uint64(s.Align) != 0 {
				t.Errorf("base %#x segment %d address %#x is not the aligned layout address %#x",
					base, n, s.Address, wantAddresses[n])
			}
		}
		if rb.End != wantEnd {
			t.Errorf("end %#x want %#x", rb.End, wantEnd)
		}
		entry, ok := rb.Export(rb.EntrySymbol)
		if !ok || rb.Entry != entry.Address {
			t.Fatalf("entry not updated: manifest %#x export %+v ok=%v", rb.Entry, entry, ok)
		}
		for _, x := range rb.Exports {
			if got := rb.Segments[x.Segment].Address + uint64(x.Offset); x.Address != got {
				t.Errorf("export %s address %#x != segment+offset %#x", x.Name, x.Address, got)
			}
		}
		if err := rb.Validate(); err != nil {
			t.Fatalf("rebased image invalid at base %#x: %v", base, err)
		}
		wire := rbWire(t, rb)
		decoded, err := image.Decode(wire)
		if err != nil {
			t.Fatalf("decode rebased image: %v", err)
		}
		if !bytes.Equal(rbWire(t, decoded), wire) {
			t.Fatal("rebased image wire round trip differs")
		}

		machine, run := rbRunMachine(t, rb, vm.Options{})
		if run.Reason != vm.StoppedHalted || run.State.Registers[0] != 42 ||
			run.State.Registers[2] != 0 || run.State.Steps != 14 {
			t.Fatalf("rebased run at %#x: %+v", base, run)
		}
		resultExport, _ := rb.Export("result")
		if got := rbReadU64(t, machine, resultExport.Address); got != 42 {
			t.Fatalf("result at new address %#x = %d", resultExport.Address, got)
		}

		var weak *image.Fixup
		for n := range rb.Fixups {
			if rb.Fixups[n].Name == "optional" {
				weak = &rb.Fixups[n]
			}
		}
		if weak == nil || !weak.Unbound || weak.Target != 0 || weak.Encoded != 0 {
			t.Fatalf("unresolved weak fixup not kept zero: %+v", weak)
		}
	}

	if !bytes.Equal(rbWire(t, original), originalWire) {
		t.Fatal("Rebase mutated the original image")
	}
	machine, run := rbRunMachine(t, original, vm.Options{})
	if run.Reason != vm.StoppedHalted || run.State.Registers[0] != 42 || run.State.Registers[2] != 0 {
		t.Fatalf("original no longer runs correctly: %+v", run)
	}
	if got := rbReadU64(t, machine, originalResult.Address); got != 42 {
		t.Fatalf("original result = %d", got)
	}
}

// TestRebaseContractThroughVMOptions exercises the load-time path in vm.Load
// and the LoadAt convenience constructor.
func TestRebaseContractThroughVMOptions(t *testing.T) {
	m := rbDemoMaterialized(t)
	i, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	wireBefore := rbWire(t, i)

	_, run := rbRunMachine(t, i, vm.Options{Base: 0x20000})
	if run.Reason != vm.StoppedHalted || run.State.Registers[0] != 42 || run.State.Registers[2] != 0 {
		t.Fatalf("vm Options.Base run: %+v", run)
	}
	loaded, err := vm.Load(i, vm.Options{Base: 0x20000})
	if err != nil {
		t.Fatal(err)
	}
	regions := loaded.Regions()
	if regions[0].Address != 0x20000 {
		t.Fatalf("first region at %#x, want 0x20000", regions[0].Address)
	}
	if _, err := loaded.Run(context.Background(), vm.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	rbResult, err := loaded.Read(0x20068, 8)
	if err != nil || binary.LittleEndian.Uint64(rbResult) != 42 {
		t.Fatalf("rebased result bytes %x err=%v", rbResult, err)
	}

	at, err := vm.LoadAt(i, vm.Options{}, 0x21000)
	if err != nil {
		t.Fatal(err)
	}
	if regions := at.Regions(); regions[0].Address != 0x21000 {
		t.Fatalf("LoadAt first region %#x", regions[0].Address)
	}
	if !bytes.Equal(rbWire(t, i), wireBefore) {
		t.Fatal("vm rebasing mutated the input image")
	}
}

// TestRebaseContractAliasedDefinitionsIdentity is the core aliasing contract:
// two distinct definitions share the original address 0x1000 (a zero-size
// align-1 section followed by an align-4096 section). After moving to an
// unaligned base they land at different addresses and each field follows its
// own definition via the rebase identity records.
func TestRebaseContractAliasedDefinitionsIdentity(t *testing.T) {
	o := rbAssemble(t, "alias", `
.section .za code 1
alias_a:
.section .zb code 4096
alias_b:
nop
.section .text code 16
.global _start
_start:
movi r1, alias_a
movi r2, alias_b
halt
`)
	i, err := linkparcel.Link([]resolver.Input{{Object: o}},
		linkparcel.Options{Layout: layout.Options{Base: layout.DefaultBase}})
	if err != nil {
		t.Fatal(err)
	}
	start, ok := i.Export("_start")
	if !ok || start.Address != 0x1010 {
		t.Fatalf("unexpected entry %+v ok=%v", start, ok)
	}
	var aFix, bFix *image.Fixup
	for n := range i.Fixups {
		switch i.Fixups[n].Name {
		case "alias_a":
			aFix = &i.Fixups[n]
		case "alias_b":
			bFix = &i.Fixups[n]
		}
	}
	if aFix == nil || bFix == nil || aFix.Target != 0x1000 || bFix.Target != 0x1000 {
		t.Fatalf("expected colliding original targets, a=%+v b=%+v", aFix, bFix)
	}
	if aFix.TargetSegment != 0 || bFix.TargetSegment != 1 {
		t.Fatalf("identity targets not recorded: a seg %d b seg %d", aFix.TargetSegment, bFix.TargetSegment)
	}

	rb, err := linkparcel.Rebase(i, 0x1234)
	if err != nil {
		t.Fatal(err)
	}
	var ra, rbFix *image.Fixup
	for n := range rb.Fixups {
		switch rb.Fixups[n].Name {
		case "alias_a":
			ra = &rb.Fixups[n]
		case "alias_b":
			rbFix = &rb.Fixups[n]
		}
	}
	if ra == nil || ra.Target != 0x1234 || ra.Place != 0x2012 || ra.Encoded != 0x1234 {
		t.Fatalf("alias_a rebased field wrong: %+v", ra)
	}
	if rbFix == nil || rbFix.Target != 0x2000 || rbFix.Place != 0x201c || rbFix.Encoded != 0x2000 {
		t.Fatalf("alias_b rebased field wrong: %+v", rbFix)
	}

	_, run := rbRunMachine(t, rb, vm.Options{})
	st := run.State
	if run.Reason != vm.StoppedHalted || st.Steps != 3 || st.Registers[1] != 0x1234 || st.Registers[2] != 0x2000 {
		t.Fatalf("aliased run %+v", run)
	}

	wireBefore := rbWire(t, i)
	_, run2 := rbRunMachine(t, i, vm.Options{Base: 0x1234})
	if run2.State.Registers[1] != 0x1234 || run2.State.Registers[2] != 0x2000 {
		t.Fatalf("vm Base aliased run %+v", run2.State.Registers)
	}
	if !bytes.Equal(rbWire(t, i), wireBefore) {
		t.Fatal("aliased rebase mutated original image")
	}
	if i.Fixups[0].Target != 0x1000 || i.Fixups[1].Target != 0x1000 {
		t.Fatal("original fixup addresses changed")
	}
}

// TestRebaseContractRangeFailureRejectsBeforeExecution ensures an out-of-range
// field aborts the rebase with a RangeError, leaves no rebased image, and
// leaves the original image executable and byte-identical.
func TestRebaseContractRangeFailureRejectsBeforeExecution(t *testing.T) {
	o := rbAssemble(t, "range", `
.section .text code 1
.global _start
_start:
halt
.section .data data 4
target:
.abs32 target
`)
	i, err := linkparcel.Link([]resolver.Input{{Object: o}},
		linkparcel.Options{Layout: layout.Options{Base: layout.DefaultBase}})
	if err != nil {
		t.Fatal(err)
	}
	wireBefore := rbWire(t, i)
	dataBefore := bytes.Clone(i.Segments[1].Data)

	rb, err := linkparcel.Rebase(i, 1<<32)
	if rb != nil {
		t.Fatalf("expected no rebased image on range failure, got %+v", rb)
	}
	var rangeErr *layout.RangeError
	if !errors.As(err, &rangeErr) || rangeErr.Kind != object.Abs32 {
		t.Fatalf("expected abs32 RangeError, got %v", err)
	}

	if _, err := vm.Load(i, vm.Options{Base: 1 << 32}); err == nil {
		t.Fatal("vm.Load accepted an out-of-range rebase")
	}
	if !bytes.Equal(rbWire(t, i), wireBefore) {
		t.Fatal("failed rebase changed encoded image")
	}
	if !bytes.Equal(i.Segments[1].Data, dataBefore) {
		t.Fatal("failed rebase changed segment payload")
	}
	_, run := rbRunMachine(t, i, vm.Options{})
	if run.Reason != vm.StoppedHalted || run.State.Steps != 1 {
		t.Fatalf("original image did not run after rejected rebase: %+v", run)
	}
}

// TestRebaseContractUnresolvedWeakWithAddend verifies that an unresolved weak
// symbol stays at address zero while its explicit addend still reaches the
// field.
func TestRebaseContractUnresolvedWeakWithAddend(t *testing.T) {
	o := rbAssemble(t, "weakadd", `
.section .text code 1
.global _start
.weakextern missing
_start:
movi r2, missing+4
halt
`)
	i, err := linkparcel.Link([]resolver.Input{{Object: o}},
		linkparcel.Options{Layout: layout.Options{Base: layout.DefaultBase}})
	if err != nil {
		t.Fatal(err)
	}
	if len(i.Rebase) != 1 || i.Rebase[0].TargetSegment != -1 {
		t.Fatalf("expected one unbound weak rebase record: %+v", i.Rebase)
	}
	for _, base := range []uint64{0x1000, 0x5000, 0x12345} {
		_, run := rbRunMachine(t, i, vm.Options{Base: base})
		if run.Reason != vm.StoppedHalted || run.State.Registers[2] != 4 {
			t.Fatalf("base %#x: weak+addend register = %d run=%+v", base, run.State.Registers[2], run)
		}
	}
}

// TestRebaseContractLegacyImageWithoutInfo runs an image that has no rebase
// table and fixups at its linked address and rejects an explicit rebase.
func TestRebaseContractLegacyImageWithoutInfo(t *testing.T) {
	m := rbDemoMaterialized(t)
	i, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	legacy := &image.Image{Manifest: i.Manifest}
	legacy.Rebase = nil
	if err := legacy.Validate(); err != nil {
		t.Fatalf("legacy-shaped image invalid: %v", err)
	}
	_, run := rbRunMachine(t, legacy, vm.Options{})
	if run.Reason != vm.StoppedHalted || run.State.Registers[0] != 42 {
		t.Fatalf("legacy image run: %+v", run)
	}
	_, err = linkparcel.Rebase(legacy, 0x20000)
	if !errors.Is(err, image.ErrNoRebaseInfo) {
		t.Fatalf("expected ErrNoRebaseInfo, got %v", err)
	}
	if _, err := vm.Load(legacy, vm.Options{Base: 0x20000}); !errors.Is(err, image.ErrNoRebaseInfo) {
		t.Fatalf("vm Load base on legacy image: %v", err)
	}
	decoded, err := image.Decode(rbWire(t, legacy))
	if err != nil {
		t.Fatal(err)
	}
	if len(decoded.Rebase) != 0 {
		t.Fatal("legacy round trip gained rebase records")
	}
}

// TestRebaseContractAnchoredImageRejected confines the feature to images
// linked without section-class anchors; the anchored image itself still runs.
func TestRebaseContractAnchoredImageRejected(t *testing.T) {
	o := rbAssemble(t, "anchored", `
.section .text code 16
.global _start
_start:
halt
.section .data data 8
value:
.u64 7
`)
	i, err := linkparcel.Link([]resolver.Input{{Object: o}}, linkparcel.Options{
		Layout: layout.Options{
			Base:     0x1000,
			KindBase: map[object.Kind]uint64{object.Code: 0x3000},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if i.Entry != 0x3000 {
		t.Fatalf("anchored entry %#x", i.Entry)
	}
	_, err = linkparcel.Rebase(i, 0x9000)
	if err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Fatalf("expected anchor-scope rejection, got %v", err)
	}
	if _, err := vm.Load(i, vm.Options{Base: 0x9000}); err == nil {
		t.Fatal("vm.Load accepted rebasing an anchored image")
	}
	_, run := rbRunMachine(t, i, vm.Options{})
	if run.Reason != vm.StoppedHalted {
		t.Fatalf("anchored image should still run: %+v", run)
	}
}

// TestRebaseContractAbs32FieldRecomputed checks a positive abs32 field moves
// to the new address and is re-encoded (not just delta-adjusted).
func TestRebaseContractAbs32FieldRecomputed(t *testing.T) {
	o := rbAssemble(t, "abs32", `
.section .text code 16
.global _start
_start:
halt
.section .data data 4
.global target
target:
.abs32 target
`)
	i, err := linkparcel.Link([]resolver.Input{{Object: o}},
		linkparcel.Options{Layout: layout.Options{Base: layout.DefaultBase}})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := linkparcel.Rebase(i, 0x20000)
	if err != nil {
		t.Fatal(err)
	}
	target, ok := rb.Export("target")
	if !ok || target.Address != 0x20004 {
		t.Fatalf("target export %+v ok=%v", target, ok)
	}
	var fix *image.Fixup
	for n := range rb.Fixups {
		if rb.Fixups[n].Name == "target" {
			fix = &rb.Fixups[n]
		}
	}
	if fix == nil || fix.Kind != object.Abs32 || fix.Encoded != 0x20004 || fix.Target != 0x20004 {
		t.Fatalf("abs32 fixup not recomputed: %+v", fix)
	}
	machine, run := rbRunMachine(t, rb, vm.Options{})
	if run.Reason != vm.StoppedHalted {
		t.Fatalf("run: %+v", run)
	}
	raw, err := machine.Read(target.Address, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(raw); got != 0x20004 {
		t.Fatalf("abs32 field bytes = %#x", got)
	}
}

// TestRebaseContractLoadsHaveIndependentMemory verifies that two loads of the
// same image at different bases own independent memories and that fresh loads
// start from zero BSS.
func TestRebaseContractLoadsHaveIndependentMemory(t *testing.T) {
	m := rbDemoMaterialized(t)
	i, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	rbA, err := linkparcel.Rebase(i, 0x20000)
	if err != nil {
		t.Fatal(err)
	}
	rbB, err := linkparcel.Rebase(i, 0x30000)
	if err != nil {
		t.Fatal(err)
	}
	mA, err := vm.Load(rbA, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	mB, err := vm.Load(rbB, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := rbReadU64(t, mA, 0x20068); got != 0 {
		t.Fatalf("fresh A result = %d", got)
	}
	if got := rbReadU64(t, mB, 0x30068); got != 0 {
		t.Fatalf("fresh B result = %d", got)
	}
	if _, err := mA.Run(context.Background(), vm.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := rbReadU64(t, mB, 0x30068); got != 0 {
		t.Fatalf("B memory affected by A load: %d", got)
	}
	if got := rbReadU64(t, mA, 0x20068); got != 42 {
		t.Fatalf("A result after run = %d", got)
	}
	if _, err := mB.Run(context.Background(), vm.RunOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := rbReadU64(t, mB, 0x30068); got != 42 {
		t.Fatalf("B result after run = %d", got)
	}
	if got := rbReadU64(t, mA, 0x20068); got != 42 {
		t.Fatalf("A memory changed after B run: %d", got)
	}
	mC, err := vm.Load(i, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := rbReadU64(t, mC, 0x1068); got != 0 {
		t.Fatalf("original-base fresh load result = %d", got)
	}
}
