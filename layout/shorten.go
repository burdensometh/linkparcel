package layout

import (
	"errors"
	"fmt"
	"sort"

	"linkparcel/object"
	"linkparcel/resolver"
)

// Each relocatable jmp/jz/jnz is assembled with the long encoding: an opcode,
// an optional register byte and a four-byte PC32 displacement field. Relaxation
// may replace it in the image with the matching short opcode and one signed
// displacement byte. Every such replacement saves exactly three bytes, so all
// offsets after the instruction move by the same cumulative amount.
type branchSpec struct {
	long     object.Opcode
	short    object.Opcode
	dispAt   uint32 // displacement field offset relative to the opcode
	regAt    uint32 // register byte offset relative to the opcode
	hasReg   bool
	longLen  uint32
	shortLen uint32
}

var branchSpecs = map[object.Opcode]branchSpec{
	object.Jmp: {
		long: object.Jmp, short: object.JmpShort,
		dispAt: 1, regAt: 0, hasReg: false, longLen: 5, shortLen: 2,
	},
	object.Jz: {
		long: object.Jz, short: object.JzShort,
		dispAt: 2, regAt: 1, hasReg: true, longLen: 6, shortLen: 3,
	},
	object.Jnz: {
		long: object.Jnz, short: object.JnzShort,
		dispAt: 2, regAt: 1, hasReg: true, longLen: 6, shortLen: 3,
	},
}

// branch is one source relocation that can be relaxed into a short branch.
type branch struct {
	order     int // index in the layout-ordered branch slice
	unit      int
	section   int // object section index inside plan.Units[unit]
	placement int // index in Result.Placements
	reloc     int // relocation index inside plan.Units[unit].Object.Relocations
	spec      branchSpec
	start     uint32 // source offset of the long opcode
	relocOff  uint32 // source offset of the PC32 field
	name      string
	addend    int64
	target    resolver.Ref // resolved target reference
	bound     bool         // false for an absent weak definition (address zero)
}

type geomSection struct {
	ref      SectionRef
	kind     object.Kind
	align    uint32
	srcSize  uint32
	base     uint64 // final linked address of the section
	size     uint32 // final byte count after relaxation
	end      uint64
	branches []*branch // branches in this section, ordered by source offset
	prefix   []int     // prefix[k] = shortened branches among branches[:k]
}

// geometry is the final (or trial) placement induced by one short/long decision
// vector. Addresses and offsets are all expressed in the compacted image.
type geometry struct {
	base     uint64
	end      uint64
	sections []*geomSection
	byRef    map[SectionRef]int
	short    []bool
}

// discoverBranches walks every placed code section with the same instruction
// boundaries the disassembler uses and pairs long branch instructions with
// their PC32 relocations. The returned slice is in placement/source order and
// branchByReloc keys (unit, relocation index).
func discoverBranches(plan *resolver.Plan, a *assignment) ([]*branch, map[[2]int]*branch, error) {
	branches := make([]*branch, 0)
	byReloc := make(map[[2]int]*branch)
	for pi := range a.Placements {
		pl := &a.Placements[pi]
		if pl.Kind != object.Code {
			continue
		}
		ui, si := pl.Ref.Unit, pl.Ref.Section
		unit := plan.Units[ui]
		o := unit.Object
		sec := o.Sections[si]
		relAt := make(map[uint32]int)
		for ri, r := range o.Relocations {
			if r.Section == si {
				relAt[r.Offset] = ri
			}
		}
		var off uint32
		for off < uint32(len(sec.Data)) {
			ins, err := object.DecodeInstruction(sec.Data[off:])
			if err != nil {
				off++
				continue
			}
			if spec, ok := branchSpecs[ins.Op]; ok {
				if ri, found := relAt[off+spec.dispAt]; found {
					r := o.Relocations[ri]
					if r.Kind == object.PC32 {
						ref := resolver.Ref{Unit: ui, Symbol: r.Symbol}
						target, bound, rerr := plan.ResolveRef(ref)
						if rerr != nil {
							return nil, nil, fmt.Errorf("%s:%s+%#x against %q: %w",
								unit.Origin.Label, sec.Name, r.Offset, o.Symbols[r.Symbol].Name, rerr)
						}
						b := &branch{
							order: len(branches), unit: ui, section: si, placement: pi, reloc: ri,
							spec: spec, start: off, relocOff: r.Offset,
							name: o.Symbols[r.Symbol].Name, addend: r.Addend,
							target: target, bound: bound,
						}
						branches = append(branches, b)
						byReloc[[2]int{ui, ri}] = b
					}
				}
			}
			off += uint32(ins.Length)
		}
	}
	return branches, byReloc, nil
}

// computeGeometry lays sections out with their final sizes. The traversal and
// alignment rules are identical to assignment.place; only the per-section size
// is reduced by three bytes for every branch marked short.
func computeGeometry(plan *resolver.Plan, options Options, branches []*branch, short []bool) (*geometry, error) {
	g := &geometry{base: options.Base, byRef: make(map[SectionRef]int), short: short}
	bySection := make(map[SectionRef][]*branch)
	for _, b := range branches {
		ref := SectionRef{Unit: b.unit, Section: b.section}
		bySection[ref] = append(bySection[ref], b)
	}
	totalInitialized := uint64(0)
	cursor := options.Base
	for _, kind := range order {
		start := cursor
		if requested, ok := options.KindBase[kind]; ok {
			if requested < cursor {
				return nil, fmt.Errorf("%s base %#x precedes layout end %#x", kind, requested, cursor)
			}
			start = requested
		}
		first := true
		for ui, unit := range plan.Units {
			for si, sec := range unit.Object.Sections {
				if sec.Kind != kind {
					continue
				}
				totalInitialized += uint64(len(sec.Data))
				if totalInitialized > options.MaxInitializedBytes {
					return nil, fmt.Errorf("initialized image byte limit exceeded")
				}
				if first {
					cursor = start
					first = false
				}
				ref := SectionRef{Unit: ui, Section: si}
				gs := &geomSection{ref: ref, kind: kind, align: sec.Align, srcSize: sec.Size}
				gs.branches = bySection[ref]
				gs.prefix = make([]int, len(gs.branches)+1)
				shortCount := 0
				for k, b := range gs.branches {
					if short[b.order] {
						shortCount++
					}
					gs.prefix[k+1] = shortCount
				}
				if uint32(3*shortCount) > sec.Size {
					return nil, fmt.Errorf("%s:%s: relaxation shrinks section below zero",
						unit.Origin.Label, sec.Name)
				}
				gs.size = sec.Size - uint32(3*shortCount)
				address, err := object.Align(cursor, sec.Align)
				if err != nil {
					return nil, err
				}
				if uint64(gs.size) > ^uint64(0)-address {
					return nil, errors.New("section end overflows address space")
				}
				gs.base = address
				gs.end = address + uint64(gs.size)
				if gs.end-options.Base > options.MaxSpan {
					return nil, fmt.Errorf("end %#x exceeds span %d from base %#x",
						gs.end, options.MaxSpan, options.Base)
				}
				g.byRef[ref] = len(g.sections)
				g.sections = append(g.sections, gs)
				cursor = gs.end
			}
		}
	}
	g.end = cursor
	return g, nil
}

// remap maps a source offset inside a section to its offset in the compacted
// image. Each shortened branch whose instruction starts before x removes three
// bytes ahead of x. Offsets at a shortened instruction's own start exclude
// that instruction, which keeps a label sitting on the branch at its opcode.
func (gs *geomSection) remap(x uint32) uint32 {
	n := sort.Search(len(gs.branches), func(k int) bool {
		return gs.branches[k].start >= x
	})
	return x - uint32(3*gs.prefix[n])
}

func (g *geometry) sectionFor(ref SectionRef) (*geomSection, error) {
	qi, ok := g.byRef[ref]
	if !ok {
		return nil, fmt.Errorf("section %+v lacks a placement", ref)
	}
	return g.sections[qi], nil
}

// refAddress is the final linked address of a resolved symbol reference.
func (g *geometry) refAddress(plan *resolver.Plan, ref resolver.Ref) (uint64, error) {
	s := plan.Symbol(ref)
	gs, err := g.sectionFor(SectionRef{Unit: ref.Unit, Section: s.Section})
	if err != nil {
		return 0, fmt.Errorf("symbol %q: %w", s.Name, err)
	}
	return gs.base + uint64(gs.remap(s.Offset)), nil
}

func (g *geometry) branchTargetAddress(plan *resolver.Plan, b *branch) (uint64, error) {
	if !b.bound {
		return 0, nil
	}
	return g.refAddress(plan, b.target)
}

// branchShortEncoded evaluates the short displacement for b in this geometry.
// b must be marked short in g's decision vector. The displacement base is the
// final end of the short instruction (the byte after the one-byte field).
// The returned byte is the little-endian two's-complement displacement.
func (g *geometry) branchShortEncoded(plan *resolver.Plan, b *branch) (byte, bool) {
	if !g.short[b.order] {
		return 0, false
	}
	gs, err := g.sectionFor(SectionRef{Unit: b.unit, Section: b.section})
	if err != nil {
		return 0, false
	}
	end := gs.base + uint64(gs.remap(b.start)) + uint64(b.spec.shortLen)
	address, err := g.branchTargetAddress(plan, b)
	if err != nil {
		return 0, false
	}
	encoded, err := Evaluate(object.PC8, address, b.addend, end-1)
	if err != nil {
		return 0, false
	}
	return byte(encoded), true
}

// trialShortEncoded evaluates b's short displacement in the hypothetical
// layout G(S∪{b}) where S is the decision vector g was built from and b is
// currently pending (not short in S). It applies b's single three-byte removal
// to the coordinates without rebuilding the whole layout: b's own start and
// section base are unaffected by its removal, its target offset shifts only
// when b precedes the target in the same section, and a target section placed
// after b's section inherits the alignment-replayed cursor perturbation.
// The result is identical to building G(S∪{b}) and calling
// branchShortEncoded there.
func (g *geometry) trialShortEncoded(plan *resolver.Plan, options Options, b *branch) (byte, bool) {
	qbRef := SectionRef{Unit: b.unit, Section: b.section}
	qbi, ok := g.byRef[qbRef]
	if !ok {
		return 0, false
	}
	qb := g.sections[qbi]
	end := qb.base + uint64(qb.remap(b.start)) + uint64(b.spec.shortLen)

	var address uint64
	if b.bound {
		s := plan.Symbol(b.target)
		qtRef := SectionRef{Unit: b.target.Unit, Section: s.Section}
		qti, ok := g.byRef[qtRef]
		if !ok {
			return 0, false
		}
		qt := g.sections[qti]
		off := qt.remap(s.Offset)
		if qti == qbi && b.start < s.Offset {
			// b's own removal precedes the target symbol inside this section.
			off -= 3
		}
		base := qt.base
		if qti > qbi {
			base = g.baseAfterSingleFlip(options, qbi, qti)
		}
		address = base + uint64(off)
	}
	encoded, err := Evaluate(object.PC8, address, b.addend, end-1)
	if err != nil {
		return 0, false
	}
	return byte(encoded), true
}

// baseAfterSingleFlip replays placement from section qbi (whose final size
// shrinks by three because its pending branch is tentatively shortened) up to
// section qti, reproducing alignment and kind-anchor rules exactly.
func (g *geometry) baseAfterSingleFlip(options Options, qbi, qti int) uint64 {
	cursor := g.sections[qbi].end - 3
	for k := qbi + 1; k <= qti; k++ {
		gs := g.sections[k]
		if gs.kind != g.sections[k-1].kind {
			if requested, ok := options.KindBase[gs.kind]; ok && requested >= cursor {
				cursor = requested
			}
		}
		address, err := object.Align(cursor, gs.align)
		if err != nil {
			return gs.base
		}
		if k == qti {
			return address
		}
		cursor = address + uint64(gs.size)
	}
	return g.sections[qti].base
}

// relaxBranches reaches the shortening fixed point in synchronous rounds.
// Each round lays out the current decision vector and commits every pending
// branch whose exact single-flip trial layout (G(S∪{b})) encodes a valid
// signed byte. Recomputing the layout on the next round discovers cascades
// (shortening one jump can bring another into range). The round ends when no
// pending branch admits a legal one-branch extension; a final full-layout
// validation guards against simultaneous batch interactions, dropping any
// branch that did not survive the combined relayout.
func relaxBranches(plan *resolver.Plan, options Options, branches []*branch) ([]bool, *geometry, error) {
	m := len(branches)
	short := make([]bool, m)
	for round := 0; round < 2*m+16; round++ {
		g, err := computeGeometry(plan, options, branches, short)
		if err != nil {
			return nil, nil, err
		}
		var additions []int
		for i, b := range branches {
			if short[i] {
				continue
			}
			if _, ok := g.trialShortEncoded(plan, options, b); ok {
				additions = append(additions, i)
			}
		}
		if len(additions) > 0 {
			for _, i := range additions {
				short[i] = true
			}
			continue
		}
		bad := -1
		for i, b := range branches {
			if short[i] {
				if _, ok := g.branchShortEncoded(plan, b); !ok {
					bad = i
					break
				}
			}
		}
		if bad < 0 {
			return short, g, nil
		}
		short[bad] = false
	}
	return nil, nil, fmt.Errorf("branch relaxation did not converge for %d relocatable jumps", m)
}
