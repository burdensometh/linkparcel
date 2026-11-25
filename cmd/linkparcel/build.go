package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"linkparcel"
	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/object"
)

func assemble(_ context.Context, _, stderr io.Writer, args []string) error {
	fs := flags("assemble", stderr)
	out := fs.String("o", "", "object output")
	name := fs.String("name", "", "object identity")
	if err := positional(fs, args, 1, 1, "linkparcel assemble -o object.lpo source.lpa.s"); err != nil {
		return err
	}
	input, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer input.Close()
	if *name == "" {
		base := filepath.Base(input.Name())
		*name = strings.TrimSuffix(base, filepath.Ext(base))
	}
	o, err := object.Assemble(*name, input)
	if err != nil {
		return err
	}
	return writeObject(*out, o)
}

func makeObject(_ context.Context, _, stderr io.Writer, args []string) error {
	fs := flags("object", stderr)
	out := fs.String("o", "", "object output")
	if err := positional(fs, args, 1, 1, "linkparcel object -o object.lpo object.json"); err != nil {
		return err
	}
	input, err := os.Open(fs.Arg(0))
	if err != nil {
		return err
	}
	defer input.Close()
	o, err := object.DecodeJSON(input)
	if err != nil {
		return err
	}
	return writeObject(*out, o)
}

func writeObject(path string, o *object.Object) error {
	data, err := object.Encode(o)
	if err != nil {
		return err
	}
	return linkparcel.WriteBytes(path, data)
}

func pack(_ context.Context, _, stderr io.Writer, args []string) error {
	fs := flags("pack", stderr)
	out := fs.String("o", "", "archive output")
	name := fs.String("name", "", "archive identity")
	if err := positional(fs, args, 1, archive.MaxMembers, "linkparcel pack -o library.lpa [member=]object.lpo ..."); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("archive output path required")
	}
	if *name == "" {
		*name = filepath.Base(*out)
	}
	inputs := make([]archive.Input, 0, fs.NArg())
	for _, arg := range fs.Args() {
		member, path, explicit := strings.Cut(arg, "=")
		if !explicit {
			path = member
			member = filepath.Base(path)
		}
		f, b, err := linkparcel.ReadFile(path)
		if err != nil {
			return err
		}
		if f != linkparcel.ObjectFormat {
			return fmt.Errorf("%s is not an object", path)
		}
		o, err := object.Decode(b)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		inputs = append(inputs, archive.Input{Name: member, Object: o})
	}
	a, err := archive.New(*name, inputs)
	if err != nil {
		return err
	}
	return linkparcel.WriteBytes(*out, archive.Encode(a))
}

func extract(_ context.Context, _, stderr io.Writer, args []string) error {
	fs := flags("extract", stderr)
	out := fs.String("o", "", "object output")
	if err := positional(fs, args, 2, 2, "linkparcel extract -o member.lpo library.lpa member"); err != nil {
		return err
	}
	f, b, err := linkparcel.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	if f != linkparcel.ArchiveFormat {
		return errors.New("extract input must be an archive")
	}
	a, err := archive.Decode(b)
	if err != nil {
		return err
	}
	index, err := memberIndex(a, fs.Arg(1))
	if err != nil {
		return err
	}
	o, err := a.Extract(index)
	if err != nil {
		return err
	}
	return writeObject(*out, o)
}

func memberIndex(a *archive.Archive, value string) (int, error) {
	for n, m := range a.Members() {
		if m.Name == value {
			return n, nil
		}
	}
	if index, err := strconv.ParseUint(value, 10, 16); err == nil {
		if _, found := a.Member(int(index)); found {
			return int(index), nil
		}
	}
	return 0, fmt.Errorf("member %q not found", value)
}

func link(_ context.Context, _, stderr io.Writer, args []string) error {
	fs := flags("link", stderr)
	out := fs.String("o", "", "executable output")
	mapPath := fs.String("manifest", "", "optional JSON manifest output")
	var settings sharedFlags
	settings.bind(fs)
	if err := positional(fs, args, 1, 4096, "linkparcel link -o program.lpi input ..."); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("image output path required")
	}
	if *mapPath != "" {
		match, err := sameDestination(*out, *mapPath)
		if err != nil {
			return err
		}
		if match {
			return errors.New("image and manifest destinations coincide")
		}
	}
	options, err := settings.finish()
	if err != nil {
		return err
	}
	inputs, err := linkparcel.ReadInputs(fs.Args())
	if err != nil {
		return err
	}
	linked, err := linkparcel.Link(inputs, options)
	if err != nil {
		return err
	}
	encoded, err := image.Encode(linked)
	if err != nil {
		return err
	}
	if err := linkparcel.WriteBytes(*out, encoded); err != nil {
		return err
	}
	if *mapPath != "" {
		return linkparcel.WriteFile(*mapPath, linked.WriteManifest)
	}
	return nil
}

func sameDestination(a, b string) (bool, error) {
	first, err := filepath.Abs(a)
	if err != nil {
		return false, err
	}
	second, err := filepath.Abs(b)
	if err != nil {
		return false, err
	}
	if first == second {
		return true, nil
	}
	f, e1 := os.Stat(first)
	s, e2 := os.Stat(second)
	return e1 == nil && e2 == nil && os.SameFile(f, s), nil
}
