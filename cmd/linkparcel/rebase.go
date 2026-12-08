package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"linkparcel"
	"linkparcel/image"
)

// rebaseCmd writes a copy of an image relocated to another base. The input
// file is never modified; the output image carries the recomputed addresses
// and fields and can be run by the ordinary run command.
func rebaseCmd(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("rebase", stderr)
	out := fs.String("o", "", "rebased image output")
	var baseFlag, loadBaseFlag, rebaseBaseFlag, rebaseFlag uint64
	fs.Uint64Var(&baseFlag, "base", 0, "new base address")
	fs.Uint64Var(&loadBaseFlag, "load-base", 0, "alias for --base")
	fs.Uint64Var(&rebaseBaseFlag, "rebase-base", 0, "alias for --base")
	fs.Uint64Var(&rebaseFlag, "rebase", 0, "alias for --base")
	if err := positional(fs, args, 1, 1, "linkparcel rebase -o out.lpi --base 0x... program.lpi"); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("image output path required")
	}
	base, err := resolveRebaseBase(baseFlag, loadBaseFlag, rebaseBaseFlag, rebaseFlag)
	if err != nil {
		return err
	}
	if base == 0 {
		return errors.New("rebase requires a nonzero --base address")
	}
	i, err := linkparcel.ReadImage(fs.Arg(0))
	if err != nil {
		return err
	}
	rebased, err := linkparcel.Rebase(i, base)
	if err != nil {
		return err
	}
	data, err := image.Encode(rebased)
	if err != nil {
		return err
	}
	if err := linkparcel.WriteBytes(*out, data); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "rebased %s to %#x: %d segments, %d fixups\n",
		fs.Arg(0), base, len(rebased.Segments), len(rebased.Fixups))
	return err
}
