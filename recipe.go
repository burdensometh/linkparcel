package linkparcel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strconv"

	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
)

const (
	RecipeVersion       = 1
	MaxRecipeBytes      = 1 << 20
	MaxRecipeInputBytes = 256 << 20
)

type Recipe struct {
	Version  int                    `json:"version"`
	Entry    string                 `json:"entry,omitempty"`
	Require  []string               `json:"require,omitempty"`
	Base     string                 `json:"base,omitempty"`
	Span     string                 `json:"max_span,omitempty"`
	MaxBytes string                 `json:"max_bytes,omitempty"`
	Anchors  map[object.Kind]string `json:"anchors,omitempty"`
	// Prune enables section-level pruning for both recipe builds and
	// recipe -verify audits. GCSections and PruneSections accept the same
	// setting under alternative option spellings.
	Prune         bool          `json:"prune,omitempty"`
	GCSections    bool          `json:"gc_sections,omitempty"`
	PruneSections bool          `json:"prune_sections,omitempty"`
	GC            bool          `json:"gc,omitempty"`
	Inputs        []RecipeInput `json:"inputs"`
}

type RecipeInput struct {
	Label   string         `json:"label"`
	Source  string         `json:"source,omitempty"`
	File    string         `json:"file,omitempty"`
	Members []RecipeMember `json:"members,omitempty"`
}

type RecipeMember struct {
	Name   string `json:"name"`
	Source string `json:"source,omitempty"`
	File   string `json:"file,omitempty"`
}

type Materialized struct {
	Options Options
	Inputs  []resolver.Input
	Files   []RecipeFile
}

type RecipeFile struct {
	Path   string `json:"path"`
	Bytes  int    `json:"bytes"`
	Digest string `json:"sha256"`
}

func ReadRecipe(r io.Reader) (Recipe, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxRecipeBytes+1))
	if err != nil {
		return Recipe{}, err
	}
	if len(raw) > MaxRecipeBytes {
		return Recipe{}, errors.New("recipe exceeds byte limit")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var out Recipe
	if err := d.Decode(&out); err != nil {
		return Recipe{}, err
	}
	if err := d.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return Recipe{}, errors.New("expected exactly one recipe")
	}
	return out, out.Validate()
}

func (r Recipe) Validate() error {
	if r.Version != RecipeVersion {
		return fmt.Errorf("unsupported recipe version %d", r.Version)
	}
	if len(r.Inputs) == 0 || len(r.Inputs) > resolver.MaxUnits {
		return errors.New("invalid recipe input count")
	}
	if _, err := r.linkOptions(); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for n, input := range r.Inputs {
		if err := object.CheckName(input.Label); err != nil || seen[input.Label] {
			return fmt.Errorf("input %d has invalid or duplicate label", n)
		}
		seen[input.Label] = true
		if err := validateRecipeInput(input); err != nil {
			return fmt.Errorf("input %s: %w", input.Label, err)
		}
	}
	return nil
}

func validateRecipeInput(in RecipeInput) error {
	if len(in.Members) == 0 {
		return validateRecipeFile(in.Source, in.File)
	}
	if in.Source != "" || in.File != "" || len(in.Members) > archive.MaxMembers {
		return errors.New("invalid inline archive input")
	}
	seen := make(map[string]bool, len(in.Members))
	for n, m := range in.Members {
		if err := object.CheckName(m.Name); err != nil || seen[m.Name] {
			return fmt.Errorf("member %d has invalid or duplicate name", n)
		}
		seen[m.Name] = true
		if err := validateRecipeFile(m.Source, m.File); err != nil {
			return fmt.Errorf("member %s: %w", m.Name, err)
		}
	}
	return nil
}

func validateRecipeFile(source, file string) error {
	if (source == "") == (file == "") {
		return errors.New("supply one source or file")
	}
	name := file
	if name == "" {
		name = source
	}
	if !fs.ValidPath(name) || name == "." {
		return fmt.Errorf("invalid recipe path %q", name)
	}
	for _, c := range name {
		if c == '\\' || c == ':' || c < 32 || c == 127 {
			return fmt.Errorf("invalid recipe path %q", name)
		}
	}
	return nil
}

func (r Recipe) linkOptions() (Options, error) {
	o := Options{
		Entry:         r.Entry,
		Require:       append([]string(nil), r.Require...),
		Prune:         r.Prune || r.GCSections || r.PruneSections || r.GC,
		GCSections:    r.GCSections,
		PruneSections: r.PruneSections,
	}
	if r.Entry != "" {
		if err := object.CheckName(r.Entry); err != nil {
			return o, fmt.Errorf("invalid recipe entry: %w", err)
		}
	}
	for _, name := range r.Require {
		if err := object.CheckName(name); err != nil {
			return o, fmt.Errorf("invalid recipe root: %w", err)
		}
	}
	var err error
	o.Layout.Base, err = recipeNumber("base", r.Base, layout.DefaultBase)
	if err != nil {
		return o, err
	}
	o.Layout.MaxSpan, err = recipeNumber("max_span", r.Span, layout.DefaultMaxSpan)
	if err != nil {
		return o, err
	}
	o.Layout.MaxInitializedBytes, err = recipeNumber("max_bytes", r.MaxBytes, layout.DefaultMaxBytes)
	if err != nil {
		return o, err
	}
	o.Layout.KindBase = make(map[object.Kind]uint64, len(r.Anchors))
	kinds := make([]string, 0, len(r.Anchors))
	for kind := range r.Anchors {
		kinds = append(kinds, string(kind))
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		k := object.Kind(kind)
		if !k.Valid() || r.Anchors[k] == "" {
			return o, fmt.Errorf("invalid recipe anchor %q", kind)
		}
		address, err := recipeNumber(kind, r.Anchors[k], 0)
		if err != nil {
			return o, err
		}
		o.Layout.KindBase[k] = address
	}
	return o, nil
}

func recipeNumber(name, value string, fallback uint64) (uint64, error) {
	if value == "" {
		return fallback, nil
	}
	out, err := strconv.ParseUint(value, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid recipe %s: %w", name, err)
	}
	return out, nil
}

type materializer struct {
	root  fs.FS
	total int64
	files map[string]recipeData
}

type recipeData struct {
	raw    []byte
	record RecipeFile
}

func (r Recipe) Materialize(root fs.FS) (Materialized, error) {
	if root == nil {
		return Materialized{}, errors.New("recipe filesystem is required")
	}
	if err := r.Validate(); err != nil {
		return Materialized{}, err
	}
	options, err := r.linkOptions()
	if err != nil {
		return Materialized{}, err
	}
	m := materializer{root: root, files: make(map[string]recipeData)}
	out := Materialized{Options: options, Inputs: make([]resolver.Input, 0, len(r.Inputs))}
	for _, input := range r.Inputs {
		decoded, err := m.input(input)
		if err != nil {
			return Materialized{}, fmt.Errorf("input %s: %w", input.Label, err)
		}
		out.Inputs = append(out.Inputs, decoded)
	}
	for _, v := range m.files {
		out.Files = append(out.Files, v.record)
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Path < out.Files[j].Path })
	return out, nil
}

func (m *materializer) read(path string, limit int64) ([]byte, error) {
	if known, ok := m.files[path]; ok {
		if int64(len(known.raw)) > limit {
			return nil, fmt.Errorf("%s exceeds recipe file limit", path)
		}
		return known.raw, nil
	}
	f, err := m.root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	remaining := min(limit, MaxRecipeInputBytes-m.total)
	raw, err := io.ReadAll(io.LimitReader(f, remaining+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > remaining {
		return nil, fmt.Errorf("%s exceeds recipe byte budget", path)
	}
	m.total += int64(len(raw))
	m.files[path] = recipeData{raw: raw, record: RecipeFile{
		Path: path, Bytes: len(raw), Digest: digestBytes(raw),
	}}
	return raw, nil
}

func (m *materializer) input(in RecipeInput) (resolver.Input, error) {
	out := resolver.Input{Label: in.Label}
	var err error
	switch {
	case in.Source != "":
		out.Object, err = m.object(in.Label, in.Source, "")
	case len(in.Members) > 0:
		out.Archive, err = m.archive(in.Label, in.Members)
	default:
		b, e := m.read(in.File, archive.MaxEncodedSize)
		if e != nil {
			return out, e
		}
		if len(b) < 4 {
			return out, errors.New("incomplete parcel input")
		}
		f, e := Detect(b[:4])
		if e != nil {
			return out, e
		}
		switch f {
		case ObjectFormat:
			out.Object, err = object.Decode(b)
		case ArchiveFormat:
			out.Archive, err = archive.Decode(b)
		default:
			err = errors.New("executable image cannot be used as a recipe input")
		}
	}
	return out, err
}

func (m *materializer) object(name, source, path string) (*object.Object, error) {
	if source != "" {
		b, err := m.read(source, object.MaxEncodedSize)
		if err != nil {
			return nil, err
		}
		return object.Assemble(name, bytes.NewReader(b))
	}
	b, err := m.read(path, object.MaxEncodedSize)
	if err != nil {
		return nil, err
	}
	return object.Decode(b)
}

func (m *materializer) archive(label string, members []RecipeMember) (*archive.Archive, error) {
	inputs := make([]archive.Input, 0, len(members))
	for _, member := range members {
		o, err := m.object(member.Name, member.Source, member.File)
		if err != nil {
			return nil, fmt.Errorf("member %s: %w", member.Name, err)
		}
		inputs = append(inputs, archive.Input{Name: member.Name, Object: o})
	}
	return archive.New(label, inputs)
}

func (m Materialized) Link() (*image.Image, error) {
	return Link(m.Inputs, m.Options)
}

func (m Materialized) Audit(i *image.Image) (AuditReport, error) {
	return Audit(i, m.Inputs, m.Options)
}
