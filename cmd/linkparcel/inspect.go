package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"linkparcel"
	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/object"
)

type archiveReport struct {
	Name    string           `json:"name"`
	Members []archive.Member `json:"members"`
	Exports []archive.Export `json:"exports"`
}

func inspect(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("inspect", stderr)
	if err := positional(fs, args, 1, 1, "linkparcel inspect artifact"); err != nil {
		return err
	}
	f, b, err := linkparcel.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	switch f {
	case linkparcel.ObjectFormat:
		o, err := object.Decode(b)
		if err != nil {
			return err
		}
		return object.EncodeJSON(stdout, o)
	case linkparcel.ArchiveFormat:
		a, err := archive.Decode(b)
		if err != nil {
			return err
		}
		return jsonTo(stdout, archiveReport{Name: a.Name(), Members: a.Members(), Exports: a.Exports()})
	case linkparcel.ImageFormat:
		i, err := image.Decode(b)
		if err != nil {
			return err
		}
		return i.WriteManifest(stdout)
	}
	return errors.New("unrecognized artifact")
}

func verify(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("verify", stderr)
	if err := positional(fs, args, 1, 1, "linkparcel verify artifact"); err != nil {
		return err
	}
	f, b, err := linkparcel.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	switch f {
	case linkparcel.ObjectFormat:
		_, err = object.Decode(b)
	case linkparcel.ArchiveFormat:
		var a *archive.Archive
		a, err = archive.Decode(b)
		if err == nil {
			err = a.Verify()
		}
	case linkparcel.ImageFormat:
		_, err = image.Decode(b)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "verified %s (%d bytes)\n", f, len(b))
	return err
}

func audit(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("audit", stderr)
	var settings sharedFlags
	settings.bind(fs)
	if err := positional(fs, args, 2, 4097, "linkparcel audit [link options] program.lpi original-input ..."); err != nil {
		return err
	}
	options, err := settings.finish()
	if err != nil {
		return err
	}
	i, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	inputs, err := linkparcel.ReadInputs(fs.Args()[1:])
	if err != nil {
		return err
	}
	report, err := linkparcel.Audit(i, inputs, options)
	if err != nil {
		return err
	}
	if err := jsonTo(stdout, report); err != nil {
		return err
	}
	if !report.OK() {
		return statusError{code: 3, message: "image does not agree with its original inputs"}
	}
	return nil
}

func mapImage(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("map", stderr)
	if err := positional(fs, args, 1, 1, "linkparcel map program.lpi"); err != nil {
		return err
	}
	i, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	return i.WriteMap(stdout)
}

func diffImages(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("diff", stderr)
	limit := fs.Int("limit", 50, "maximum differences printed")
	if err := positional(fs, args, 2, 2, "linkparcel diff before.lpi after.lpi"); err != nil {
		return err
	}
	before, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	after, err := linkparcel.ReadImage(fs.Arg(1))
	if err != nil {
		return err
	}
	report, err := image.Compare(before, after, *limit)
	if err != nil {
		return err
	}
	if err := jsonTo(stdout, report); err != nil {
		return err
	}
	if report.Count != 0 {
		return statusError{code: 3, message: "images differ"}
	}
	return nil
}

func disassemble(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("disassemble", stderr)
	segment := fs.String("segment", "", "code segment index")
	if err := positional(fs, args, 1, 1, "linkparcel disassemble [-segment index] program.lpi"); err != nil {
		return err
	}
	i, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	if *segment != "" {
		index, err := strconv.ParseUint(*segment, 10, 32)
		if err != nil || index >= uint64(len(i.Segments)) {
			return errors.New("invalid segment index")
		}
		s := i.Segments[index]
		if s.Kind != object.Code {
			return errors.New("selected segment is not code")
		}
		return object.Disassemble(stdout, s.Address, s.Data)
	}
	for index, s := range i.Segments {
		if s.Kind == object.Code {
			if _, err := fmt.Fprintf(stdout, "segment %d %s from %s\n", index, s.Name, i.Units[s.Unit].Label); err != nil {
				return err
			}
			if err := object.Disassemble(stdout, s.Address, s.Data); err != nil {
				return err
			}
		}
	}
	return nil
}
