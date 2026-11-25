package image

import (
	"bufio"
	"fmt"
	"io"
)

type mapWriter struct {
	out *bufio.Writer
	err error
}

func (m *mapWriter) line(format string, args ...any) {
	if m.err == nil {
		_, m.err = fmt.Fprintf(m.out, format+"\n", args...)
	}
}

func (i *Image) WriteMap(out io.Writer) error {
	if err := i.Validate(); err != nil {
		return err
	}
	m := &mapWriter{out: bufio.NewWriter(out)}
	m.line("image [%#x,%#x) entry %s at %#x", i.Base, i.End, i.EntrySymbol, i.Entry)
	m.line("placements")
	end := i.Base
	for n, s := range i.Segments {
		if s.Address > end {
			m.line("  gap [%#x,%#x) %d bytes", end, s.Address, s.Address-end)
		}
		end = s.Address + uint64(s.Size)
		m.line("  %4d [%#x,%#x) %-6s align=%d file=%d unit=%d %s:%s",
			n, s.Address, end, s.Kind, s.Align, s.FileSize, s.Unit, i.Units[s.Unit].Label, s.Name)
	}
	m.line("exports")
	for _, sym := range i.Exports {
		m.line("  %#016x %-6s segment=%d+%#x size=%d %s",
			sym.Address, sym.Binding, sym.Segment, sym.Offset, sym.Size, sym.Name)
	}
	m.line("relocations")
	for _, f := range i.Fixups {
		target := hexAddress(f.Target)
		if f.Unbound {
			target = "absent weak"
		}
		m.line("  %#016x %-5s segment=%d+%#x %s target=%s addend=%d value=%#x",
			f.Place, f.Kind, f.Segment, f.Offset, f.Name, target, f.Addend, f.Encoded)
	}
	if len(i.Extractions) > 0 {
		m.line("archive extraction")
		for _, e := range i.Extractions {
			from := "root"
			if e.Demand.From != nil {
				from = fmt.Sprintf("unit %d symbol %d", e.Demand.From.Unit, e.Demand.From.Symbol)
			}
			m.line("  unit=%d %s needed %s from %s", e.Unit, e.Origin.Label, e.Demand.Name, from)
		}
	}
	if m.err != nil {
		return m.err
	}
	return m.out.Flush()
}
