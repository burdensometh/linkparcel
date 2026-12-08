package image

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
)

// ErrNoRebaseInfo is returned when an image predates load-time rebase
// information. Such images keep running at their linked addresses; they
// cannot be moved by Rebase.
var ErrNoRebaseInfo = errors.New("image carries no rebase information")

// LayoutAddresses reproduces the linker's default placement rule for images
// that did not specify section-class anchors: segments are taken in manifest
// (placement) order, the running cursor starts at base, and every segment is
// placed at the next address satisfying its own power-of-two alignment.
func LayoutAddresses(segments []Segment, base uint64) ([]uint64, uint64, error) {
	cursor := base
	addresses := make([]uint64, len(segments))
	for n, s := range segments {
		address, err := object.Align(cursor, s.Align)
		if err != nil {
			return nil, 0, fmt.Errorf("segment %d: %w", n, err)
		}
		if uint64(s.Size) > math.MaxUint64-address {
			return nil, 0, fmt.Errorf("segment %d end overflows address space", n)
		}
		addresses[n] = address
		cursor = address + uint64(s.Size)
	}
	return addresses, cursor, nil
}

// clone returns a deep-enough copy of the image for rebasing: manifest slices
// and every segment payload are independent of the receiver. The Extraction
// Demand.From pointers are shared but never mutated.
func (i *Image) clone() *Image {
	out := &Image{Manifest: i.Manifest}
	out.Units = append([]resolver.Origin(nil), i.Units...)
	out.Extractions = append([]resolver.Extraction(nil), i.Extractions...)
	out.Rebase = append([]RebaseRecord(nil), i.Rebase...)
	out.Segments = make([]Segment, len(i.Segments))
	for n, s := range i.Segments {
		s.Data = bytes.Clone(s.Data)
		out.Segments[n] = s
	}
	out.Exports = append([]Export(nil), i.Exports...)
	out.Fixups = append([]Fixup(nil), i.Fixups...)
	return out
}

// Rebase returns a copy of i loaded conceptually at base. Segment addresses
// are rearranged with the same class/unit/section order and alignment rules
// used at link time (without kind anchors), and every entry, export and
// absolute or PC-relative field is recomputed against the new addresses.
//
// The receiver is never modified: all planning and encoding happens on a
// private copy. If any field cannot be encoded at the new addresses, an error
// is returned before any machine is created; the original image and every
// other load remain untouched. An image whose stored layout does not match
// the anchor-free alignment rule (for example one linked with kind anchors)
// is rejected because the supported scope is anchor-free images only.
func Rebase(i *Image, base uint64) (*Image, error) {
	return i.rebaseTo(base)
}

// Rebased, RebaseAt and RebaseTo are method-form aliases for the package
// level Rebase function. The manifest's rebase records remain available as
// the Image.Rebase field.
func (i *Image) Rebased(base uint64) (*Image, error) {
	return i.rebaseTo(base)
}

func (i *Image) RebaseAt(base uint64) (*Image, error) {
	return i.rebaseTo(base)
}

func (i *Image) RebaseTo(base uint64) (*Image, error) {
	return i.rebaseTo(base)
}

// RebaseImage is an explicit-constructor alias.
func RebaseImage(i *Image, base uint64) (*Image, error) {
	return i.rebaseTo(base)
}

func (i *Image) rebaseTo(base uint64) (*Image, error) {
	if i == nil {
		return nil, errors.New("nil image")
	}
	if err := i.Validate(); err != nil {
		return nil, err
	}
	// Verify that the recorded layout is exactly what the anchor-free rule
	// produces from the image's own link base. This both identifies images
	// built with kind anchors and guarantees that recomputing from base uses
	// the same arrangement the linker intended.
	original, originalEnd, err := LayoutAddresses(i.Segments, i.Base)
	if err != nil {
		return nil, err
	}
	for n, s := range i.Segments {
		if original[n] != s.Address {
			return nil, fmt.Errorf(
				"image segment %d at %#x does not match alignment layout %#x from base %#x; "+
					"rebasing supports images linked without section-class anchors",
				n, s.Address, original[n], i.Base)
		}
	}
	if originalEnd != i.End {
		return nil, fmt.Errorf("image end %#x disagrees with alignment layout end %#x", i.End, originalEnd)
	}
	// Images written before rebase information carried the applied fixups
	// without target identity. An image with no fields at all needs no
	// records: only its entry and exports move.
	if len(i.Rebase) == 0 && len(i.Fixups) > 0 {
		return nil, ErrNoRebaseInfo
	}
	newAddresses, newEnd, err := LayoutAddresses(i.Segments, base)
	if err != nil {
		return nil, err
	}

	// Plan every field first. A failure here aborts before the copy is
	// published or any byte is changed in the caller's image.
	type plannedField struct {
		record  RebaseRecord
		place   uint64
		target  uint64
		encoded uint64
	}
	planned := make([]plannedField, 0, len(i.Rebase))
	for n, r := range i.Rebase {
		width := r.Kind.Width()
		if r.Segment < 0 || r.Segment >= len(i.Segments) || width == 0 {
			return nil, fmt.Errorf("rebase record %d has invalid field segment or encoding", n)
		}
		fieldSegment := i.Segments[r.Segment]
		if uint64(r.Offset)+uint64(width) > uint64(len(fieldSegment.Data)) {
			return nil, fmt.Errorf("rebase record %d field outside segment %d payload", n, r.Segment)
		}
		var target uint64
		switch {
		case r.TargetSegment == -1:
			// Unresolved weak reference: the absent definition is address zero
			// and must not move with the image base.
			target = 0
		case r.TargetSegment < -1 || r.TargetSegment >= len(i.Segments):
			return nil, fmt.Errorf("rebase record %d references invalid target segment %d", n, r.TargetSegment)
		default:
			target = newAddresses[r.TargetSegment] + uint64(r.TargetOffset)
		}
		place := newAddresses[r.Segment] + uint64(r.Offset)
		encoded, err := layout.Evaluate(r.Kind, target, r.Addend, place)
		if err != nil {
			return nil, fmt.Errorf("rebase field segment %d+%#x (%s): %w",
				r.Segment, r.Offset, r.Kind, err)
		}
		planned = append(planned, plannedField{
			record: r, place: place, target: target, encoded: encoded,
		})
	}

	out := i.clone()
	out.Base = base
	out.End = newEnd
	for n := range out.Segments {
		out.Segments[n].Address = newAddresses[n]
	}
	// Index applied-fixup records by their field location so each rebase
	// record updates its manifest counterpart in O(1) instead of scanning.
	fixupIndex := make(map[[2]int]int, len(out.Fixups))
	for fi := range out.Fixups {
		f := &out.Fixups[fi]
		fixupIndex[[2]int{f.Segment, int(f.Offset)}] = fi
	}
	for _, p := range planned {
		r := p.record
		seg := &out.Segments[r.Segment]
		if err := layout.Put(seg.Data[r.Offset:], r.Kind, p.encoded); err != nil {
			return nil, fmt.Errorf("rebase field segment %d+%#x: %w", r.Segment, r.Offset, err)
		}
		// Keep the applied-fixup manifest record consistent with the new bytes
		// so the rebased image verifies exactly like a linked one.
		if fi, ok := fixupIndex[[2]int{r.Segment, int(r.Offset)}]; ok {
			f := &out.Fixups[fi]
			f.Target = p.target
			f.Place = p.place
			f.Encoded = p.encoded
			if r.TargetSegment == -1 {
				f.Unbound = true
				f.TargetSegment = -1
				f.TargetOffset = 0
			} else {
				f.Unbound = false
				f.TargetSegment = r.TargetSegment
				f.TargetOffset = r.TargetOffset
			}
		}
	}
	// Payload digests cover the patched field bytes and must describe the
	// rebased payload.
	for n := range out.Segments {
		out.Segments[n].Digest = sum(out.Segments[n].Data)
	}
	for n := range out.Exports {
		x := &out.Exports[n]
		if x.Segment < 0 || x.Segment >= len(out.Segments) {
			return nil, fmt.Errorf("export %q references invalid segment %d", x.Name, x.Segment)
		}
		x.Address = out.Segments[x.Segment].Address + uint64(x.Offset)
	}
	entry, ok := out.Export(out.EntrySymbol)
	if !ok {
		return nil, fmt.Errorf("entry symbol %q missing from exports", out.EntrySymbol)
	}
	out.Entry = entry.Address
	if err := out.Validate(); err != nil {
		return nil, fmt.Errorf("rebased image failed validation: %w", err)
	}
	return out, nil
}
