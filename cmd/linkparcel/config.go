package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"linkparcel"
	"linkparcel/layout"
	"linkparcel/object"
)

func flags(name string, stderr io.Writer) *flag.FlagSet {
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(stderr)
	return set
}

func positional(fs *flag.FlagSet, args []string, min, max int, usage string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < min || fs.NArg() > max {
		return statusError{code: 2, message: "usage: " + usage}
	}
	return nil
}

func jsonTo(out io.Writer, value any) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(value)
}

type list []string

func (l *list) Set(value string) error {
	if value == "" {
		return errors.New("expected nonempty value")
	}
	*l = append(*l, value)
	return nil
}

func (l *list) String() string {
	return strings.Join(*l, ",")
}

type sharedFlags struct {
	options linkparcel.Options
	roots   list
	anchors list
}

func (s *sharedFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&s.options.Entry, "entry", linkparcel.DefaultEntry, "entry symbol")
	fs.Uint64Var(&s.options.Layout.Base, "base", layout.DefaultBase, "minimum image address")
	fs.Uint64Var(&s.options.Layout.MaxSpan, "max-span", layout.DefaultMaxSpan, "maximum address span")
	fs.Uint64Var(&s.options.Layout.MaxInitializedBytes, "max-bytes", layout.DefaultMaxBytes, "maximum initialized bytes")
	fs.Var(&s.roots, "require", "keep a required definition (repeatable)")
	fs.Var(&s.anchors, "anchor", "kind=address placement anchor (repeatable)")
	pruneUsage := "prune sections unreachable from the entry and -require roots"
	fs.BoolVar(&s.options.Prune, "gc-sections", false, pruneUsage)
	fs.BoolVar(&s.options.Prune, "prune", false, "alias for -gc-sections")
	fs.BoolVar(&s.options.Prune, "prune-sections", false, "alias for -gc-sections")
	fs.BoolVar(&s.options.Prune, "section-gc", false, "alias for -gc-sections")
}

func (s *sharedFlags) finish() (linkparcel.Options, error) {
	s.options.Require = s.roots
	s.options.Layout.KindBase = make(map[object.Kind]uint64, len(s.anchors))
	for _, v := range s.anchors {
		key, value, exists := strings.Cut(v, "=")
		k := object.Kind(key)
		if !exists || !k.Valid() {
			return linkparcel.Options{}, fmt.Errorf("invalid anchor %q", v)
		}
		if _, ok := s.options.Layout.KindBase[k]; ok {
			return linkparcel.Options{}, fmt.Errorf("duplicate anchor for %q", k)
		}
		n, err := strconv.ParseUint(value, 0, 64)
		if err != nil {
			return linkparcel.Options{}, fmt.Errorf("anchor %q: %w", v, err)
		}
		s.options.Layout.KindBase[k] = n
	}
	return s.options, nil
}

func parseRegister(spec string) (int, uint64, error) {
	left, right, ok := strings.Cut(spec, "=")
	if !ok || !strings.HasPrefix(left, "r") {
		return 0, 0, fmt.Errorf("expected rN=value, got %q", spec)
	}
	reg, err := strconv.ParseUint(left[1:], 10, 8)
	if err != nil || reg >= object.RegisterCount {
		return 0, 0, fmt.Errorf("invalid register %q", left)
	}
	n, err := strconv.ParseUint(right, 0, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid register value %q", right)
	}
	return int(reg), n, nil
}
