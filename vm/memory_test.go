package vm_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"linkparcel"
	"linkparcel/image"
	"linkparcel/object"
	"linkparcel/resolver"
	"linkparcel/vm"
)

func executable(t *testing.T, source string) *image.Image {
	t.Helper()
	o, err := object.Assemble("machine", strings.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	i, err := linkparcel.Link([]resolver.Input{{Object: o}}, linkparcel.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestWriteFaultPreservesState(t *testing.T) {
	i := executable(t, `
.section text code 1
.global _start
_start:
movi r0, data
movi r1, 9
store8 r0, r1
halt
.section readonly rodata 1
.global data
data:
.byte 7
`)
	m, err := vm.Load(i, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Run(context.Background(), vm.RunOptions{Budget: 2})
	if err != nil || r.Reason != vm.StoppedBudget {
		t.Fatalf("run %+v, %v", r, err)
	}
	before := m.State()
	if _, err := m.Step(); err == nil {
		t.Fatal("write to read-only data succeeded")
	} else {
		var access *vm.AccessError
		if !errors.As(err, &access) || access.Access != vm.Write {
			t.Fatalf("wrong failure %v", err)
		}
	}
	if m.State() != before {
		t.Fatal("fault committed machine state")
	}
	d, err := m.Read(before.Registers[0], 1)
	if err != nil || len(d) != 1 || d[0] != 7 {
		t.Fatalf("readonly byte %v, %v", d, err)
	}
}

func TestBreakpointAndBudgetResume(t *testing.T) {
	i := executable(t, `
.section text code 1
.global _start
_start:
nop
jmp _start
`)
	m, err := vm.Load(i, vm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	options := vm.RunOptions{Budget: 3, TraceLimit: 1, Breakpoints: []uint64{i.Entry}}
	r, err := m.Run(context.Background(), options)
	if err != nil || r.Reason != vm.StoppedBreakpoint || r.State.Steps != 0 {
		t.Fatalf("initial run %+v, %v", r, err)
	}
	options.SkipInitialBreakpoint = true
	r, err = m.Run(context.Background(), options)
	if err != nil || r.Reason != vm.StoppedBreakpoint || r.State.Steps != 2 ||
		r.TraceDropped != 1 || len(r.Trace) != 1 {
		t.Fatalf("resume %+v, %v", r, err)
	}
}
