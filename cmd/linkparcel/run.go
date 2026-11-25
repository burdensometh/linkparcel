package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"linkparcel"
	"linkparcel/image"
	"linkparcel/vm"
)

type observation struct {
	Name    string `json:"name"`
	Address uint64 `json:"address"`
	Bytes   []byte `json:"bytes"`
}

type runReport struct {
	Result       vm.Result     `json:"result"`
	Observations []observation `json:"observations,omitempty"`
	Error        string        `json:"error,omitempty"`
}

func run(ctx context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("run", stderr)
	var machine vm.Options
	var runOptions vm.RunOptions
	var registers, watches, breaks list
	fs.StringVar(&machine.EntrySymbol, "entry", "", "optional image export to execute")
	fs.Uint64Var(&machine.MaxMemoryBytes, "memory", vm.DefaultMemoryBytes, "maximum loaded bytes")
	fs.IntVar(&machine.MaxStackDepth, "stack", vm.DefaultStackDepth, "maximum entries per stack")
	fs.Uint64Var(&runOptions.Budget, "steps", vm.DefaultRunBudget, "instruction budget")
	fs.IntVar(&runOptions.TraceLimit, "trace", 0, "trace event limit")
	fs.Var(&registers, "reg", "initial rN=value (repeatable)")
	fs.Var(&watches, "read", "read symbol:length or address:length at stop (repeatable)")
	fs.Var(&breaks, "break", "stop before symbol or address (repeatable)")
	if err := positional(fs, args, 1, 1, "linkparcel run [options] program.lpi"); err != nil {
		return err
	}
	i, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	for _, spec := range registers {
		reg, value, err := parseRegister(spec)
		if err != nil {
			return err
		}
		machine.Registers[reg] = value
	}
	for _, spec := range breaks {
		address, err := symbolOrAddress(i, spec)
		if err != nil {
			return err
		}
		runOptions.Breakpoints = append(runOptions.Breakpoints, address)
	}
	requested, err := observations(i, watches)
	if err != nil {
		return err
	}
	m, err := vm.Load(i, machine)
	if err != nil {
		return err
	}
	result, runErr := m.Run(ctx, runOptions)
	report := runReport{Result: result}
	if runErr != nil {
		report.Error = runErr.Error()
	}
	for _, read := range requested {
		b, err := m.Read(read.address, read.length)
		if err != nil {
			return fmt.Errorf("observation %q: %w", read.name, err)
		}
		report.Observations = append(report.Observations, observation{Name: read.name, Address: read.address, Bytes: b})
	}
	if err := jsonTo(stdout, report); err != nil {
		return err
	}
	if runErr != nil {
		return runErr
	}
	if result.Reason == vm.StoppedBudget {
		return statusError{code: 4, message: "instruction budget reached"}
	}
	return nil
}

type rangeRequest struct {
	name    string
	address uint64
	length  uint32
}

func observations(i *image.Image, specs []string) ([]rangeRequest, error) {
	var reads []rangeRequest
	total := uint64(0)
	for _, spec := range specs {
		name, size, ok := strings.Cut(spec, ":")
		if !ok {
			return nil, fmt.Errorf("invalid observation %q", spec)
		}
		address, err := symbolOrAddress(i, name)
		if err != nil {
			return nil, err
		}
		length, err := strconv.ParseUint(size, 0, 32)
		if err != nil || length == 0 || length > 1<<20 || total+length > 1<<20 {
			return nil, fmt.Errorf("invalid observation size or total for %q", spec)
		}
		total += length
		reads = append(reads, rangeRequest{name: name, address: address, length: uint32(length)})
	}
	return reads, nil
}

func symbolOrAddress(i *image.Image, spec string) (uint64, error) {
	if sym, ok := i.Export(spec); ok {
		return sym.Address, nil
	}
	addr, err := strconv.ParseUint(spec, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("unknown image symbol or address %q", spec)
	}
	return addr, nil
}
