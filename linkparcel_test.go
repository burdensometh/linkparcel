package linkparcel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
	"linkparcel/vm"
)

func fixture(t *testing.T) Materialized {
	t.Helper()
	f, err := os.Open("testdata/demo/recipe.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := ReadRecipe(f)
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Materialize(os.DirFS("testdata/demo"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func assembled(t *testing.T, name, source string) *object.Object {
	t.Helper()
	o, err := object.Assemble(name, strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestRecipeLinkAndRun(t *testing.T) {
	m := fixture(t)
	if len(m.Files) != 4 || m.Files[0].Path != "bump.s" {
		t.Fatalf("recipe inventory %+v", m.Files)
	}
	i, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	if len(i.Extractions) != 2 || i.Extractions[0].Demand.Name != "sum" ||
		i.Extractions[0].Origin.Input != 2 || i.Extractions[1].Demand.Name != "bump" ||
		i.Extractions[1].Origin.Input != 1 {
		t.Fatalf("wrong archive closure %+v", i.Extractions)
	}
	if _, found := i.Export("unused"); found {
		t.Fatal("unreferenced archive member unexpectedly extracted")
	}
	wire, err := image.Encode(i)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := image.Decode(wire)
	if err != nil {
		t.Fatal(err)
	}
	reencoded, err := image.Encode(reloaded)
	if err != nil || !bytes.Equal(wire, reencoded) {
		t.Fatalf("image round trip differs: %v", err)
	}
	report, err := m.Audit(reloaded)
	if err != nil || !report.OK() {
		t.Fatalf("audit %+v, %v", report, err)
	}
	machine, err := vm.Load(reloaded, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := machine.Run(context.Background(), vm.RunOptions{TraceLimit: 40})
	if err != nil || run.Reason != vm.StoppedHalted || run.State.Registers[0] != 42 ||
		run.State.Registers[2] != 0 || run.State.Calls != 0 || len(run.Trace) != 14 {
		t.Fatalf("run %+v, %v", run, err)
	}
	result, _ := reloaded.Export("result")
	memory, err := machine.Read(result.Address, 8)
	if err != nil || binary.LittleEndian.Uint64(memory) != 42 {
		t.Fatalf("result %x, %v", memory, err)
	}
	second, err := vm.Load(reloaded, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := second.Read(result.Address, 8)
	if err != nil || binary.LittleEndian.Uint64(fresh) != 0 {
		t.Fatalf("fresh BSS %x, %v", fresh, err)
	}
}

func TestIndependentAuditFindsChangedNonrelocatedByte(t *testing.T) {
	m := fixture(t)
	i, err := m.Link()
	if err != nil {
		t.Fatal(err)
	}
	for n := range i.Segments {
		s := &i.Segments[n]
		if s.Kind == object.ROData {
			s.Data[0] ^= 1
			sum := sha256.Sum256(s.Data)
			s.Digest = hex.EncodeToString(sum[:])
		}
	}
	if err := i.Validate(); err != nil {
		t.Fatalf("standalone image check %v", err)
	}
	report, err := m.Audit(i)
	if err != nil || report.OK() || report.Issues[0].Field != "bytes" {
		t.Fatalf("audit %+v, %v", report, err)
	}
}

func TestRangeFailureLeavesObjectBytesUnchanged(t *testing.T) {
	o := assembled(t, "range", `
.section .text code 1
.global _start
_start:
halt
.section .data data 8
target:
.abs32 target
`)
	before := bytes.Clone(o.Sections[1].Data)
	_, err := Link([]resolver.Input{{Object: o}}, Options{
		Layout: layout.Options{Base: 1 << 32},
	})
	var rangeErr *layout.RangeError
	if !errors.As(err, &rangeErr) || rangeErr.Kind != object.Abs32 {
		t.Fatalf("expected range error, got %v", err)
	}
	if !bytes.Equal(before, o.Sections[1].Data) {
		t.Fatal("failed link modified source")
	}
}

func TestDirectWeakAndStrongSelection(t *testing.T) {
	main := assembled(t, "main", `
.section text code 1
.global _start
_start:
movi r0, chosen
halt
`)
	weak := assembled(t, "weak", ".section dat data 1\n.weak chosen\nchosen:\n.byte 1")
	strong := assembled(t, "strong", ".section dat data 1\n.global chosen\nchosen:\n.byte 2")
	a, err := archive.New("lib", []archive.Input{{Name: "strong", Object: strong}})
	if err != nil {
		t.Fatal(err)
	}
	inputs := []resolver.Input{{Object: main}, {Object: weak}, {Archive: a}}
	i, err := Link(inputs, Options{})
	if err != nil || len(i.Extractions) != 0 {
		t.Fatalf("archive extracted despite direct weak definition: %+v %v", i, err)
	}
	inputs = append(inputs, resolver.Input{Object: strong})
	j, err := Link(inputs, Options{})
	if err != nil {
		t.Fatal(err)
	}
	selected, _ := j.Export("chosen")
	if selected.Binding != object.Strong || j.Segments[selected.Segment].Unit != 2 {
		t.Fatalf("wrong strong definition %+v", selected)
	}
}

func TestRecipeRejectsPathAndUnexpectedTrailingDocument(t *testing.T) {
	for _, source := range []string{"../outside.s", "/abs", "dir\\file", "c:foo", "."} {
		r := Recipe{Version: 1, Inputs: []RecipeInput{{Label: "main", Source: source}}}
		if _, err := r.Materialize(fstest.MapFS{}); err == nil {
			t.Errorf("accepted recipe path %q", source)
		}
	}
	if _, err := ReadRecipe(strings.NewReader(`{"version":1} {}`)); err == nil {
		t.Fatal("accepted second JSON document")
	}
}
