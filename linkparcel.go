package linkparcel

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"linkparcel/archive"
	"linkparcel/image"
	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
)

func digestBytes(b []byte) string {
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

const DefaultEntry = "_start"

type Options struct {
	Entry   string
	Require []string
	Layout  layout.Options
	// Prune enables optional section-level pruning. The entry symbol and
	// every Require name are roots; reachability through relocations keeps
	// their defining sections and the archive members their live strong
	// demands need. Unreachable sections are omitted from the image together
	// with their exports and relocations, and their missing symbols neither
	// fail the link nor trigger archive extraction. When false the historical
	// whole-unit link behavior is used.
	Prune bool
	// GCSections and PruneSections are accepted aliases for Prune, matching
	// the conventional -gc-sections spelling and alternative option names.
	GCSections    bool
	PruneSections bool
}

// Pruning reports whether section-level pruning is enabled by any of the
// equivalent option fields.
func (options Options) Pruning() bool {
	return options.Prune || options.GCSections || options.PruneSections
}

func (options Options) symbols() (string, []string) {
	entry := options.Entry
	if entry == "" {
		entry = DefaultEntry
	}
	roots := make([]string, 0, 1+len(options.Require))
	roots = append(roots, entry)
	roots = append(roots, options.Require...)
	return entry, roots
}

func Link(inputs []resolver.Input, options Options) (*image.Image, error) {
	entry, roots := options.symbols()
	resolved, err := resolver.ResolveWithOptions(inputs, roots, resolver.ResolveOptions{
		Prune: options.Pruning(),
	})
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	placed, err := layout.Build(resolved, options.Layout)
	if err != nil {
		return nil, fmt.Errorf("layout: %w", err)
	}
	i, err := image.FromLink(resolved, placed, entry)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	return i, nil
}

type Format string

const (
	ObjectFormat  Format = "object"
	ArchiveFormat Format = "archive"
	ImageFormat   Format = "image"
)

func Detect(magic []byte) (Format, error) {
	if len(magic) != 4 {
		return "", errors.New("incomplete parcel magic")
	}
	switch [4]byte(magic) {
	case object.Magic:
		return ObjectFormat, nil
	case archive.Magic:
		return ArchiveFormat, nil
	case image.Magic:
		return ImageFormat, nil
	default:
		return "", fmt.Errorf("unknown parcel magic %x", magic)
	}
}

func formatLimit(format Format) int64 {
	switch format {
	case ObjectFormat:
		return object.MaxEncodedSize
	case ArchiveFormat:
		return archive.MaxEncodedSize
	case ImageFormat:
		return image.MaxEncodedSize
	}
	return 0
}

func ReadFile(path string) (Format, []byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	format, data, err := Read(file)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", path, err)
	}
	return format, data, nil
}

func Read(input io.Reader) (Format, []byte, error) {
	var magic [4]byte
	if _, err := io.ReadFull(input, magic[:]); err != nil {
		return "", nil, err
	}
	format, err := Detect(magic[:])
	if err != nil {
		return "", nil, err
	}
	limit := formatLimit(format)
	data, err := io.ReadAll(io.LimitReader(input, limit-3))
	if err != nil {
		return "", nil, err
	}
	if int64(len(data))+4 > limit {
		return "", nil, fmt.Errorf("%s exceeds encoded limit", format)
	}
	return format, append(magic[:], data...), nil
}

func ReadInputs(paths []string) ([]resolver.Input, error) {
	if len(paths) == 0 || len(paths) > resolver.MaxUnits {
		return nil, errors.New("invalid number of link input files")
	}
	inputs := make([]resolver.Input, 0, len(paths))
	for _, path := range paths {
		in, err := ReadInput(path)
		if err != nil {
			return nil, fmt.Errorf("input %s: %w", path, err)
		}
		inputs = append(inputs, in)
	}
	return inputs, nil
}

func ReadInput(path string) (resolver.Input, error) {
	format, data, err := ReadFile(path)
	if err != nil {
		return resolver.Input{}, err
	}
	input := resolver.Input{Label: filepath.Base(path)}
	switch format {
	case ObjectFormat:
		input.Object, err = object.Decode(data)
	case ArchiveFormat:
		input.Archive, err = archive.Decode(data)
	default:
		return resolver.Input{}, fmt.Errorf("executable image cannot be used as a link input")
	}
	return input, err
}

func ReadImage(path string) (*image.Image, error) {
	format, data, err := ReadFile(path)
	if err != nil {
		return nil, err
	}
	if format != ImageFormat {
		return nil, fmt.Errorf("%s must be an image", path)
	}
	i, err := image.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return i, nil
}

func WriteFile(path string, write func(io.Writer) error) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("output path required")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".parcel-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func WriteBytes(path string, data []byte) error {
	return WriteFile(path, func(out io.Writer) error {
		n, err := out.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
		return err
	})
}
