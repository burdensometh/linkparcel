package image

import (
	"encoding/binary"
	"fmt"
	"sort"

	"linkparcel/layout"
	"linkparcel/object"
)

type extent struct {
	offset uint32
	last   uint32
	index  int
}

func (i *Image) VerifyFixups() error {
	extents := make([][]extent, len(i.Segments))
	for n, f := range i.Fixups {
		width := f.Kind.Width()
		if f.Segment < 0 || f.Segment >= len(i.Segments) || width == 0 {
			return fmt.Errorf("fixup %d has invalid segment or encoding", n)
		}
		s := i.Segments[f.Segment]
		if uint64(f.Offset)+uint64(width) > uint64(len(s.Data)) ||
			f.Place != s.Address+uint64(f.Offset) || object.CheckName(f.Name) != nil {
			return fmt.Errorf("fixup %d has invalid field address or symbol", n)
		}
		if f.Unbound && f.Target != 0 {
			return fmt.Errorf("fixup %d has nonzero absent-symbol address", n)
		}
		calculated, err := layout.Evaluate(f.Kind, f.Target, f.Addend, f.Place)
		if err != nil {
			return fmt.Errorf("fixup %d: %w", n, err)
		}
		offset := s.Data[f.Offset:]
		var stored uint64
		switch width {
		case 1:
			stored = uint64(offset[0])
		case 4:
			stored = uint64(binary.LittleEndian.Uint32(offset))
		default:
			stored = binary.LittleEndian.Uint64(offset)
		}
		if f.Encoded != calculated || stored != calculated {
			return fmt.Errorf("fixup %d: claimed %#x, stored %#x, calculated %#x", n, f.Encoded, stored, calculated)
		}
		extents[f.Segment] = append(extents[f.Segment], extent{f.Offset, f.Offset + width, n})
	}
	for _, group := range extents {
		sort.Slice(group, func(i, j int) bool { return group[i].offset < group[j].offset })
		for j := 1; j < len(group); j++ {
			if group[j].offset < group[j-1].last {
				return fmt.Errorf("fixup fields %d and %d overlap", group[j-1].index, group[j].index)
			}
		}
	}
	return nil
}
