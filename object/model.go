package object

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

// The format deliberately bounds identities and ranges so they are portable
// between 32- and 64-bit hosts, even though linked addresses are uint64.
const (
	MaxName        = 255
	MaxSections    = 4096
	MaxSymbols     = 65536
	MaxRelocations = 262144
	MaxSectionSize = 16 << 20
	MaxObjectSize  = 64 << 20
	MaxAlignment   = 1 << 20
	NoSection      = -1
)

type Kind string

const (
	Code   Kind = "code"
	ROData Kind = "rodata"
	Data   Kind = "data"
	BSS    Kind = "bss"
)

func (k Kind) Valid() bool {
	switch k {
	case Code, ROData, Data, BSS:
		return true
	}
	return false
}

type Binding string

const (
	Local  Binding = "local"
	Strong Binding = "strong"
	Weak   Binding = "weak"
)

type RelocKind string

const (
	Abs32 RelocKind = "abs32"
	Abs64 RelocKind = "abs64"
	PC32  RelocKind = "pc32"
	// PC8 is an image-only effective encoding for a relaxed short branch:
	// a signed one-byte displacement measured from the end of its field.
	// Object files never carry this kind; source branch relocations are PC32.
	PC8 RelocKind = "pc8"
)

func (k RelocKind) Width() uint32 {
	switch k {
	case Abs32, PC32:
		return 4
	case Abs64:
		return 8
	case PC8:
		return 1
	}
	return 0
}

type Section struct {
	Name  string `json:"name"`
	Kind  Kind   `json:"kind"`
	Align uint32 `json:"align"`
	Size  uint32 `json:"size"`
	Data  []byte `json:"data,omitempty"`
}

type Symbol struct {
	Name    string  `json:"name"`
	Binding Binding `json:"binding"`
	Section int     `json:"section"`
	Offset  uint32  `json:"offset"`
	Size    uint32  `json:"size,omitempty"`
}

func (s Symbol) Defined() bool {
	return s.Section != NoSection
}

type Relocation struct {
	Section int       `json:"section"`
	Offset  uint32    `json:"offset"`
	Symbol  int       `json:"symbol"`
	Kind    RelocKind `json:"kind"`
	Addend  int64     `json:"addend,omitempty"`
}

type Object struct {
	Name        string       `json:"name"`
	Sections    []Section    `json:"sections"`
	Symbols     []Symbol     `json:"symbols"`
	Relocations []Relocation `json:"relocations,omitempty"`
}

type FieldError struct {
	Object string
	Field  string
	Index  int
	Reason string
}

func (e *FieldError) Error() string {
	if e.Index >= 0 {
		return fmt.Sprintf("object %q %s[%d]: %s", e.Object, e.Field, e.Index, e.Reason)
	}
	return fmt.Sprintf("object %q %s: %s", e.Object, e.Field, e.Reason)
}

func (o *Object) field(field string, index int, reason string) error {
	return &FieldError{Object: o.Name, Field: field, Index: index, Reason: reason}
}

func CheckName(s string) error {
	if s == "" || len(s) > MaxName || !utf8.ValidString(s) {
		return errors.New("expected a nonempty UTF-8 name of at most 255 bytes")
	}
	if strings.TrimSpace(s) != s {
		return errors.New("name has leading or trailing whitespace")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("name contains a control character")
		}
	}
	return nil
}

func ValidAlignment(a uint32) bool {
	return a != 0 && a <= MaxAlignment && a&(a-1) == 0
}

func (o *Object) Validate() error {
	if o == nil {
		return errors.New("nil object")
	}
	if err := CheckName(o.Name); err != nil {
		return o.field("name", -1, err.Error())
	}
	if len(o.Sections) > MaxSections || len(o.Symbols) > MaxSymbols ||
		len(o.Relocations) > MaxRelocations {
		return o.field("counts", -1, "table limit exceeded")
	}
	if err := o.validateSections(); err != nil {
		return err
	}
	if err := o.validateSymbols(); err != nil {
		return err
	}
	return o.validateRelocations()
}

func (o *Object) validateSections() error {
	names := make(map[string]bool, len(o.Sections))
	total := uint64(0)
	for i, s := range o.Sections {
		if err := CheckName(s.Name); err != nil {
			return o.field("sections", i, err.Error())
		}
		if names[s.Name] {
			return o.field("sections", i, "duplicate section name")
		}
		names[s.Name] = true
		if !s.Kind.Valid() || !ValidAlignment(s.Align) {
			return o.field("sections", i, "invalid kind or alignment")
		}
		if s.Size > MaxSectionSize {
			return o.field("sections", i, "section exceeds size limit")
		}
		total += uint64(len(s.Data))
		if total > MaxObjectSize {
			return o.field("sections", i, "object initialized bytes exceed limit")
		}
		if s.Kind == BSS {
			if len(s.Data) != 0 {
				return o.field("sections", i, "BSS cannot carry data")
			}
		} else if uint64(len(s.Data)) != uint64(s.Size) {
			return o.field("sections", i, "initialized extent differs from section size")
		}
	}
	return nil
}

func (o *Object) validateSymbols() error {
	names := make(map[string]bool, len(o.Symbols))
	for i, s := range o.Symbols {
		if err := CheckName(s.Name); err != nil {
			return o.field("symbols", i, err.Error())
		}
		if names[s.Name] {
			return o.field("symbols", i, "duplicate symbol name")
		}
		names[s.Name] = true
		switch s.Binding {
		case Local, Strong, Weak:
		default:
			return o.field("symbols", i, "unknown binding")
		}
		if !s.Defined() {
			if s.Binding == Local || s.Offset != 0 || s.Size != 0 {
				return o.field("symbols", i, "undefined symbol has local binding or extent")
			}
			continue
		}
		if s.Section < 0 || s.Section >= len(o.Sections) {
			return o.field("symbols", i, "section index out of range")
		}
		if uint64(s.Offset)+uint64(s.Size) > uint64(o.Sections[s.Section].Size) {
			return o.field("symbols", i, "extent exceeds section")
		}
	}
	return nil
}

type relocationSpan struct {
	first uint32
	last  uint32
	index int
}

func (o *Object) validateRelocations() error {
	spans := make([][]relocationSpan, len(o.Sections))
	for i, r := range o.Relocations {
		if r.Section < 0 || r.Section >= len(o.Sections) ||
			r.Symbol < 0 || r.Symbol >= len(o.Symbols) {
			return o.field("relocations", i, "section or symbol index out of range")
		}
		s := o.Sections[r.Section]
		width := r.Kind.Width()
		if width == 0 || s.Kind == BSS || uint64(r.Offset)+uint64(width) > uint64(s.Size) {
			return o.field("relocations", i, "field outside initialized section or unknown encoding")
		}
		spans[r.Section] = append(spans[r.Section], relocationSpan{
			first: r.Offset, last: r.Offset + width, index: i,
		})
	}
	for _, section := range spans {
		sort.Slice(section, func(i, j int) bool {
			return section[i].first < section[j].first
		})
		for i := 1; i < len(section); i++ {
			if section[i-1].last > section[i].first {
				return o.field("relocations", section[i].index, "overlapping fields")
			}
		}
	}
	return nil
}

func (o *Object) Clone() *Object {
	clone := *o
	clone.Sections = append([]Section(nil), o.Sections...)
	for i := range clone.Sections {
		clone.Sections[i].Data = append([]byte(nil), o.Sections[i].Data...)
	}
	clone.Symbols = append([]Symbol(nil), o.Symbols...)
	clone.Relocations = append([]Relocation(nil), o.Relocations...)
	return &clone
}

func (o *Object) DefinedGlobals() []int {
	var result []int
	for i, s := range o.Symbols {
		if s.Defined() && s.Binding != Local {
			result = append(result, i)
		}
	}
	return result
}

func Align(value uint64, alignment uint32) (uint64, error) {
	if !ValidAlignment(alignment) {
		return 0, fmt.Errorf("invalid alignment %d", alignment)
	}
	mask := uint64(alignment - 1)
	if value > math.MaxUint64-mask {
		return 0, errors.New("alignment overflows address space")
	}
	return (value + mask) &^ mask, nil
}
