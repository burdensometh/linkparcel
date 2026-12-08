package image

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"

	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
)

type Segment struct {
	Unit     int         `json:"unit"`
	Section  int         `json:"section"`
	Name     string      `json:"name"`
	Kind     object.Kind `json:"kind"`
	Align    uint32      `json:"align"`
	Address  uint64      `json:"address"`
	Size     uint32      `json:"size"`
	FileSize uint32      `json:"file_size"`
	Digest   string      `json:"sha256"`
	Data     []byte      `json:"-"`
}

type Export struct {
	Name    string         `json:"name"`
	Binding object.Binding `json:"binding"`
	Address uint64         `json:"address"`
	Segment int            `json:"segment"`
	Offset  uint32         `json:"offset"`
	Size    uint32         `json:"size"`
}

type Fixup struct {
	Segment int              `json:"segment"`
	Offset  uint32           `json:"offset"`
	Kind    object.RelocKind `json:"kind"`
	Name    string           `json:"symbol"`
	Target  uint64           `json:"target"`
	Unbound bool             `json:"unbound,omitempty"`
	Addend  int64            `json:"addend"`
	Place   uint64           `json:"place"`
	Encoded uint64           `json:"encoded"`
	// TargetSegment and TargetOffset name the exact defining segment and
	// symbol offset of the referenced definition. They make load-time rebasing
	// identity-preserving when several definitions originally shared an
	// address. TargetSegment is -1 for an unresolved weak reference.
	TargetSegment int    `json:"target_segment,omitempty"`
	TargetOffset  uint32 `json:"target_offset,omitempty"`
}

// RebaseRecord is the load-time rebase information carried by a linked image.
// Each record describes one relocatable field and the exact definition it
// refers to, so a loader can recompute the field after moving the image to
// another base while honoring every section alignment.
type RebaseRecord struct {
	Segment       int              `json:"segment"`
	Offset        uint32           `json:"offset"`
	Kind          object.RelocKind `json:"kind"`
	Addend        int64            `json:"addend"`
	TargetSegment int              `json:"target_segment"`
	TargetOffset  uint32           `json:"target_offset"`
}

// RebaseInfo and RebaseEntry are aliases for the rebase record type.
type RebaseInfo = RebaseRecord
type RebaseEntry = RebaseRecord

type Manifest struct {
	Base        uint64                `json:"base"`
	End         uint64                `json:"end"`
	Entry       uint64                `json:"entry"`
	EntrySymbol string                `json:"entry_symbol"`
	Units       []resolver.Origin     `json:"units"`
	Extractions []resolver.Extraction `json:"extractions,omitempty"`
	Segments    []Segment             `json:"segments"`
	Exports     []Export              `json:"exports"`
	Fixups      []Fixup               `json:"fixups,omitempty"`
	Rebase      []RebaseRecord        `json:"rebase,omitempty"`
}

type Image struct {
	Manifest
}

func sum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func FromLink(plan *resolver.Plan, l *layout.Result, entry string) (*Image, error) {
	if plan == nil || l == nil {
		return nil, errors.New("link result required")
	}
	out := &Image{Manifest: Manifest{
		Base: l.Base, End: l.End, EntrySymbol: entry,
		Extractions: append([]resolver.Extraction(nil), plan.Extraction...),
	}}
	for _, u := range plan.Units {
		out.Units = append(out.Units, u.Origin)
	}
	for _, p := range l.Placements {
		out.Segments = append(out.Segments, Segment{
			Unit: p.Ref.Unit, Section: p.Ref.Section, Name: p.Name, Kind: p.Kind, Align: p.Alignment,
			Address: p.Address, Size: p.Size, FileSize: uint32(len(p.Data)),
			Digest: sum(p.Data), Data: bytes.Clone(p.Data),
		})
	}
	for _, g := range l.Globals {
		out.Exports = append(out.Exports, Export{
			Name: g.Name, Binding: g.Binding, Address: g.Address,
			Segment: g.Placement, Offset: g.Offset, Size: g.Size,
		})
		if g.Name == entry {
			out.Entry = g.Address
		}
	}
	for _, p := range l.Patches {
		out.Fixups = append(out.Fixups, Fixup{
			Segment: p.Placement, Offset: p.Offset, Kind: p.Kind, Name: p.Name,
			Target: p.Address, Unbound: p.Target == nil, Addend: p.Addend,
			Place: p.Place, Encoded: p.Encoded,
			TargetSegment: p.TargetPlacement, TargetOffset: p.TargetOffset,
		})
		out.Rebase = append(out.Rebase, RebaseRecord{
			Segment:       p.Placement,
			Offset:        p.Offset,
			Kind:          p.Kind,
			Addend:        p.Addend,
			TargetSegment: p.TargetPlacement,
			TargetOffset:  p.TargetOffset,
		})
	}
	if err := out.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

func (i *Image) Validate() error {
	if i == nil {
		return errors.New("nil image")
	}
	if i.Base > i.End || len(i.Units) == 0 || len(i.Units) > resolver.MaxUnits ||
		len(i.Segments) > layout.MaxPlacements || len(i.Exports) > MaxExports ||
		len(i.Fixups) > layout.MaxAppliedRelocations || len(i.Extractions) > len(i.Units) {
		return errors.New("invalid image extents or counts")
	}
	if err := i.validateOrigins(); err != nil {
		return err
	}
	if err := i.validateSegments(); err != nil {
		return err
	}
	if err := i.validateExports(); err != nil {
		return err
	}
	if err := i.validateRebase(); err != nil {
		return err
	}
	return i.VerifyFixups()
}

func (i *Image) validateRebase() error {
	for n, r := range i.Rebase {
		width := r.Kind.Width()
		if r.Segment < 0 || r.Segment >= len(i.Segments) || width == 0 {
			return fmt.Errorf("rebase record %d has invalid field segment or kind", n)
		}
		s := i.Segments[r.Segment]
		if uint64(r.Offset)+uint64(width) > uint64(len(s.Data)) {
			return fmt.Errorf("rebase record %d field lies outside segment %d payload", n, r.Segment)
		}
		switch {
		case r.TargetSegment == -1:
			if r.TargetOffset != 0 {
				return fmt.Errorf("rebase record %d unresolved weak target has nonzero offset", n)
			}
		case r.TargetSegment < -1 || r.TargetSegment >= len(i.Segments):
			return fmt.Errorf("rebase record %d has invalid target segment %d", n, r.TargetSegment)
		default:
			ts := i.Segments[r.TargetSegment]
			if uint64(r.TargetOffset) > uint64(ts.Size) {
				return fmt.Errorf("rebase record %d target offset %#x exceeds segment %d size %d",
					n, r.TargetOffset, r.TargetSegment, ts.Size)
			}
		}
	}
	return nil
}

func (i *Image) validateOrigins() error {
	extracted := make(map[int]bool, len(i.Extractions))
	for j, e := range i.Extractions {
		if e.Unit < 0 || e.Unit >= len(i.Units) || extracted[e.Unit] ||
			e.Origin != i.Units[e.Unit] || e.Origin.Member < 0 ||
			object.CheckName(e.Demand.Name) != nil {
			return fmt.Errorf("extraction %d has inconsistent origin or demand", j)
		}
		if ref := e.Demand.From; ref != nil {
			if ref.Unit < 0 || ref.Unit >= e.Unit || ref.Symbol < 0 || ref.Symbol >= object.MaxSymbols {
				return fmt.Errorf("extraction %d demand reference is invalid", j)
			}
		}
		extracted[e.Unit] = true
	}
	seen := make(map[[2]int]bool, len(i.Units))
	for j, u := range i.Units {
		key := [2]int{u.Input, u.Member}
		if u.Input < 0 || u.Input >= resolver.MaxUnits || u.Member < -1 || u.Label == "" ||
			(u.Member >= 0) != extracted[j] || seen[key] {
			return fmt.Errorf("unit %d has invalid or duplicate origin", j)
		}
		seen[key] = true
	}
	return nil
}

func (i *Image) validateSegments() error {
	end := i.Base
	total := uint64(0)
	seen := make(map[[2]int]bool, len(i.Segments))
	for index, s := range i.Segments {
		key := [2]int{s.Unit, s.Section}
		if s.Unit < 0 || s.Unit >= len(i.Units) || s.Section < 0 ||
			s.Section >= object.MaxSections || seen[key] {
			return fmt.Errorf("segment %d has invalid or duplicate section origin", index)
		}
		seen[key] = true
		if object.CheckName(s.Name) != nil || !s.Kind.Valid() || !object.ValidAlignment(s.Align) {
			return fmt.Errorf("segment %d has invalid name, kind or alignment", index)
		}
		if s.Address < end || s.Address%uint64(s.Align) != 0 ||
			uint64(s.Size) > math.MaxUint64-s.Address || s.Size > object.MaxSectionSize {
			return fmt.Errorf("segment %d has invalid or overlapping address range", index)
		}
		end = s.Address + uint64(s.Size)
		if uint64(s.FileSize) != uint64(len(s.Data)) ||
			(s.Kind == object.BSS && s.FileSize != 0) ||
			(s.Kind != object.BSS && s.FileSize != s.Size) {
			return fmt.Errorf("segment %d has invalid initialized extent", index)
		}
		total += uint64(s.FileSize)
		if total > MaxPayloadBytes {
			return errors.New("image payload exceeds limit")
		}
		if sum(s.Data) != s.Digest {
			return fmt.Errorf("segment %d digest mismatch", index)
		}
	}
	if end != i.End {
		return errors.New("image end disagrees with final segment")
	}
	return nil
}

func (i *Image) validateExports() error {
	last := ""
	entry := false
	for index, sym := range i.Exports {
		if object.CheckName(sym.Name) != nil || sym.Name <= last ||
			(sym.Binding != object.Strong && sym.Binding != object.Weak) {
			return fmt.Errorf("export %d has invalid or unordered identity", index)
		}
		last = sym.Name
		if sym.Segment < 0 || sym.Segment >= len(i.Segments) {
			return fmt.Errorf("export %q has invalid segment", sym.Name)
		}
		s := i.Segments[sym.Segment]
		if uint64(sym.Offset)+uint64(sym.Size) > uint64(s.Size) ||
			sym.Address != s.Address+uint64(sym.Offset) {
			return fmt.Errorf("export %q has invalid address or extent", sym.Name)
		}
		if sym.Name == i.EntrySymbol {
			if i.Entry != sym.Address || s.Kind != object.Code || sym.Offset >= s.Size {
				return fmt.Errorf("entry %q does not refer to executable bytes", sym.Name)
			}
			entry = true
		}
	}
	if !entry {
		return fmt.Errorf("entry symbol %q missing from exports", i.EntrySymbol)
	}
	return nil
}

func (i *Image) Export(name string) (Export, bool) {
	n := sort.Search(len(i.Exports), func(index int) bool { return i.Exports[index].Name >= name })
	if n == len(i.Exports) || i.Exports[n].Name != name {
		return Export{}, false
	}
	return i.Exports[n], true
}

func (i *Image) Find(address uint64) (int, bool) {
	n := sort.Search(len(i.Segments), func(j int) bool {
		s := i.Segments[j]
		return s.Address+uint64(s.Size) > address
	})
	if n == len(i.Segments) || i.Segments[n].Address > address || i.Segments[n].Size == 0 {
		return 0, false
	}
	return n, true
}
