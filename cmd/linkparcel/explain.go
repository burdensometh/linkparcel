package main

import (
	"context"
	"errors"
	"io"

	"linkparcel"
	"linkparcel/object"
	"linkparcel/resolver"
)

func explain(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("explain", stderr)
	entry := fs.String("entry", linkparcel.DefaultEntry, "resolution root")
	var names, roots list
	fs.Var(&names, "symbol", "symbol to explain (repeatable)")
	fs.Var(&roots, "require", "additional required symbol (repeatable)")
	if err := positional(fs, args, 1, resolver.MaxUnits, "linkparcel explain [-symbol name] input ..."); err != nil {
		return err
	}
	inputs, err := linkparcel.ReadInputs(fs.Args())
	if err != nil {
		return err
	}
	resolvedRoots := append([]string{*entry}, roots...)
	report, err := resolver.Explain(inputs, resolvedRoots, names)
	if err != nil {
		return err
	}
	return jsonTo(stdout, report)
}

func listing(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("listing", stderr)
	jsonFormat := fs.Bool("json", false, "write a structured section listing")
	if err := positional(fs, args, 1, 1, "linkparcel listing [-json] input.lpo"); err != nil {
		return err
	}
	format, data, err := linkparcel.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	if format != linkparcel.ObjectFormat {
		return errors.New("listing input must be an object")
	}
	o, err := object.Decode(data)
	if err != nil {
		return err
	}
	if *jsonFormat {
		description, err := object.Describe(o)
		if err != nil {
			return err
		}
		return jsonTo(stdout, description)
	}
	return object.WriteListing(stdout, o)
}
