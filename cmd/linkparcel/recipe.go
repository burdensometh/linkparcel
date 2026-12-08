package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"linkparcel"
	"linkparcel/image"
)

func recipe(_ context.Context, stdout, stderr io.Writer, args []string) error {
	fs := flags("recipe", stderr)
	out := fs.String("o", "", "output image path")
	verifyPath := fs.String("verify", "", "audit an existing image instead of writing")
	gcSections := fs.Bool("gc-sections", false, "enable section pruning (overrides the recipe option)")
	if err := positional(fs, args, 1, 1, "linkparcel recipe (-o output.lpi | -verify existing.lpi) recipe.json"); err != nil {
		return err
	}
	if (*out == "") == (*verifyPath == "") {
		return errors.New("supply exactly one output or verify path")
	}
	path := fs.Arg(0)
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	r, err := linkparcel.ReadRecipe(f)
	f.Close()
	if err != nil {
		return err
	}
	m, err := r.Materialize(os.DirFS(filepath.Dir(path)))
	if err != nil {
		return err
	}
	if *gcSections {
		m.Options.Prune = true
	}
	if *verifyPath != "" {
		i, err := linkparcel.ReadImage(*verifyPath)
		if err != nil {
			return err
		}
		report, err := m.Audit(i)
		if err != nil {
			return err
		}
		if err := jsonTo(stdout, report); err != nil {
			return err
		}
		if !report.OK() {
			return statusError{code: 3, message: "image does not match recipe sources"}
		}
		return nil
	}
	i, err := m.Link()
	if err != nil {
		return err
	}
	data, err := image.Encode(i)
	if err != nil {
		return err
	}
	if err := linkparcel.WriteBytes(*out, data); err != nil {
		return err
	}
	return jsonTo(stdout, m.Files)
}
