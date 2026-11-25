package object

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strings"
)

type SectionListing struct {
	Index      int                `json:"index"`
	Name       string             `json:"name"`
	Kind       Kind               `json:"kind"`
	Alignment  uint32             `json:"alignment"`
	Size       uint32             `json:"size"`
	Labels     []ListingLabel     `json:"labels,omitempty"`
	References []ListingReference `json:"references,omitempty"`
}

type ListingLabel struct {
	Index   int     `json:"index"`
	Name    string  `json:"name"`
	Binding Binding `json:"binding"`
	Offset  uint32  `json:"offset"`
	Size    uint32  `json:"size"`
}

type ListingReference struct {
	Index         int       `json:"index"`
	Offset        uint32    `json:"offset"`
	Width         uint32    `json:"width"`
	Encoding      RelocKind `json:"encoding"`
	Expression    string    `json:"expression"`
	BoundInObject bool      `json:"bound_in_object"`
}

type Listing struct {
	Name      string           `json:"name"`
	Sections  []SectionListing `json:"sections"`
	Undefined []ListingLabel   `json:"undefined,omitempty"`
}

func expression(name string, addend int64) string {
	if addend == 0 {
		return name
	}
	return fmt.Sprintf("%s%+d", name, addend)
}

func Describe(o *Object) (Listing, error) {
	if err := o.Validate(); err != nil {
		return Listing{}, err
	}
	out := Listing{Name: o.Name, Sections: make([]SectionListing, len(o.Sections))}
	for index, s := range o.Sections {
		out.Sections[index] = SectionListing{
			Index: index, Name: s.Name, Kind: s.Kind, Alignment: s.Align, Size: s.Size,
		}
	}
	for i, s := range o.Symbols {
		label := ListingLabel{Index: i, Name: s.Name, Binding: s.Binding, Offset: s.Offset, Size: s.Size}
		if s.Defined() {
			s := &out.Sections[s.Section]
			s.Labels = append(s.Labels, label)
		} else {
			out.Undefined = append(out.Undefined, label)
		}
	}
	for index, r := range o.Relocations {
		s := &out.Sections[r.Section]
		target := o.Symbols[r.Symbol]
		s.References = append(s.References, ListingReference{
			Index: index, Offset: r.Offset, Width: r.Kind.Width(),
			Encoding: r.Kind, Expression: expression(target.Name, r.Addend),
			BoundInObject: target.Defined(),
		})
	}
	for n := range out.Sections {
		entry := &out.Sections[n]
		sort.SliceStable(entry.Labels, func(i, j int) bool { return entry.Labels[i].Offset < entry.Labels[j].Offset })
		sort.Slice(entry.References, func(i, j int) bool { return entry.References[i].Offset < entry.References[j].Offset })
	}
	return out, nil
}

type listingWriter struct {
	out *bufio.Writer
	err error
}

func (w *listingWriter) line(format string, values ...any) {
	if w.err == nil {
		_, w.err = fmt.Fprintf(w.out, format+"\n", values...)
	}
}

func WriteListing(out io.Writer, o *Object) error {
	listing, err := Describe(o)
	if err != nil {
		return err
	}
	w := &listingWriter{out: bufio.NewWriter(out)}
	w.line("object %s", o.Name)
	for _, section := range listing.Sections {
		w.line("section %d %s %s align=%d size=%d", section.Index, section.Name,
			section.Kind, section.Alignment, section.Size)
		data := o.Sections[section.Index].Data
		if section.Kind == Code {
			w.code(data, section)
		} else {
			w.data(data, section)
		}
	}
	for _, label := range listing.Undefined {
		w.line("undefined %s %s", label.Binding, label.Name)
	}
	if w.err != nil {
		return w.err
	}
	return w.out.Flush()
}

func (w *listingWriter) code(data []byte, s SectionListing) {
	label, ref := 0, 0
	for offset := uint32(0); offset < s.Size; {
		label = w.labels(s.Labels, label, offset)
		i, err := DecodeInstruction(data[offset:])
		if err != nil {
			w.line("  %08x  %02x                       .byte %#x", offset, data[offset], data[offset])
			ref = w.refs(s.References, ref, offset+1)
			offset++
			continue
		}
		end := offset + uint32(i.Length)
		w.line("  %08x  %-23x  %s", offset, data[offset:end], i.String())
		ref = w.refs(s.References, ref, end)
		for label < len(s.Labels) && s.Labels[label].Offset < end {
			l := s.Labels[label]
			w.line("             symbol %s begins inside instruction at +%#x", l.Name, l.Offset)
			label++
		}
		offset = end
	}
	w.labels(s.Labels, label, s.Size)
}

func (w *listingWriter) labels(labels []ListingLabel, from int, offset uint32) int {
	for from < len(labels) && labels[from].Offset == offset {
		l := labels[from]
		w.line("  %s: %s size=%d", l.Name, l.Binding, l.Size)
		from++
	}
	return from
}

func (w *listingWriter) refs(references []ListingReference, from int, before uint32) int {
	for from < len(references) && references[from].Offset < before {
		r := references[from]
		w.line("             +%#x %s %s", r.Offset, r.Encoding, r.Expression)
		from++
	}
	return from
}

func (w *listingWriter) data(data []byte, s SectionListing) {
	label, ref := 0, 0
	if s.Kind == BSS {
		w.line("  reserve %d", s.Size)
		for _, l := range s.Labels {
			w.line("  %s: %s +%#x size=%d", l.Name, l.Binding, l.Offset, l.Size)
		}
		return
	}
	for off := uint32(0); off < s.Size; {
		label = w.labels(s.Labels, label, off)
		end := min(off+16, s.Size)
		if label < len(s.Labels) && s.Labels[label].Offset < end {
			end = s.Labels[label].Offset
		}
		raw := fmt.Sprintf("% x", data[off:end])
		w.line("  %08x  %s", off, strings.TrimSpace(raw))
		ref = w.refs(s.References, ref, end)
		off = end
	}
	w.labels(s.Labels, label, s.Size)
}
