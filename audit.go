package linkparcel

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
	"sort"

	"linkparcel/image"
	"linkparcel/layout"
	"linkparcel/object"
	"linkparcel/resolver"
)

type AuditIssue struct {
	Field  string `json:"field"`
	Detail string `json:"detail"`
}

type AuditReport struct {
	Units    int          `json:"units"`
	Segments int          `json:"segments"`
	Exports  int          `json:"exports"`
	Fixups   int          `json:"fixups"`
	Issues   []AuditIssue `json:"issues"`
	Omitted  int          `json:"omitted_issues,omitempty"`
}

func (r AuditReport) OK() bool {
	return len(r.Issues) == 0 && r.Omitted == 0
}

func (r *AuditReport) add(field, format string, args ...any) {
	if len(r.Issues) == 200 {
		r.Omitted++
		return
	}
	r.Issues = append(r.Issues, AuditIssue{Field: field, Detail: fmt.Sprintf(format, args...)})
}

type auditContext struct {
	image    *image.Image
	plan     *resolver.Plan
	report   *AuditReport
	sections map[layout.SectionRef]int
	fixups   map[[2]int]image.Fixup
}

// Audit checks an existing image against its inputs. It uses the resolver to
// reproduce membership, then compares source bytes and addresses without
// constructing another image through the layout and image writer.
func Audit(i *image.Image, inputs []resolver.Input, options Options) (AuditReport, error) {
	if err := i.Validate(); err != nil {
		return AuditReport{}, err
	}
	entry, roots := options.symbols()
	p, err := resolver.ResolveWithOptions(inputs, roots, resolver.ResolveOptions{
		Prune: options.Pruning(),
	})
	if err != nil {
		return AuditReport{}, fmt.Errorf("resolve audit inputs: %w", err)
	}
	report := AuditReport{
		Units: len(i.Units), Segments: len(i.Segments), Exports: len(i.Exports),
		Fixups: len(i.Fixups), Issues: make([]AuditIssue, 0),
	}
	a := &auditContext{
		image: i, plan: p, report: &report,
		sections: make(map[layout.SectionRef]int, len(i.Segments)),
		fixups:   make(map[[2]int]image.Fixup, len(i.Fixups)),
	}
	if i.EntrySymbol != entry {
		report.add("entry", "image entry %q differs from requested %q", i.EntrySymbol, entry)
	}
	a.checkOrigins()
	a.checkOrder(options.Layout)
	a.indexRecords()
	a.checkExports()
	a.checkBytes()
	return report, nil
}

func refEqual(a, b *resolver.Ref) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// sectionLive mirrors layout.sectionLive for the audit's source walk.
func (a *auditContext) sectionLive(unit, section int) bool {
	if a.plan.Live == nil {
		return true
	}
	return a.plan.Live[resolver.SectionRef{Unit: unit, Section: section}]
}

// liveGlobals returns the sorted global names whose winning definition sits in
// a retained section, matching the exports layout.Build emits.
func (a *auditContext) liveGlobals() []string {
	all := a.plan.Globals()
	if a.plan.Live == nil {
		return all
	}
	live := make([]string, 0, len(all))
	for _, name := range all {
		ref := a.plan.Definitions[name]
		sym := a.plan.Symbol(ref)
		if a.plan.Live[resolver.SectionRef{Unit: ref.Unit, Section: sym.Section}] {
			live = append(live, name)
		}
	}
	return live
}

func (a *auditContext) checkOrigins() {
	if len(a.image.Units) != len(a.plan.Units) {
		a.report.add("units", "image has %d, selected sources have %d", len(a.image.Units), len(a.plan.Units))
	}
	for index, u := range a.plan.Units {
		if index < len(a.image.Units) && a.image.Units[index] != u.Origin {
			a.report.add("units", "unit %d differs from selected source %q", index, u.Origin.Label)
		}
	}
	if len(a.image.Extractions) != len(a.plan.Extraction) {
		a.report.add("extractions", "image count differs from selection history")
	}
	for j, expected := range a.plan.Extraction {
		if j >= len(a.image.Extractions) {
			break
		}
		got := a.image.Extractions[j]
		if got.Origin != expected.Origin || got.Unit != expected.Unit ||
			got.Demand.Name != expected.Demand.Name || !refEqual(got.Demand.From, expected.Demand.From) {
			a.report.add("extractions", "event %d disagrees with selection history", j)
		}
	}
}

var auditKindOrder = []object.Kind{object.Code, object.ROData, object.Data, object.BSS}

func (a *auditContext) checkOrder(o layout.Options) {
	got := a.image
	if got.Base != o.Base {
		a.report.add("base", "image uses %#x, requested %#x", got.Base, o.Base)
	}
	position := o.Base
	index := 0
	initialized := uint64(0)
	for _, kind := range auditKindOrder {
		alignBase, defined := o.KindBase[kind]
		if defined && alignBase < position {
			a.report.add("segments", "%s anchor precedes the expected cursor", kind)
			return
		}
		first := true
		for u, unit := range a.plan.Units {
			for s, source := range unit.Object.Sections {
				if source.Kind != kind {
					continue
				}
				if !a.sectionLive(u, s) {
					continue
				}
				if first && defined {
					position = alignBase
				}
				first = false
				align := uint64(source.Align)
				padding := (align - position%align) % align
				if padding > math.MaxUint64-position || math.MaxUint64-position-padding < uint64(source.Size) {
					a.report.add("segments", "source-derived layout overflows at unit %d section %d", u, s)
					return
				}
				position += padding
				if index < len(got.Segments) {
					a.checkPlacement(index, u, s, position, source)
				}
				position += uint64(source.Size)
				initialized += uint64(len(source.Data))
				index++
			}
		}
	}
	if index != len(got.Segments) || position != got.End {
		a.report.add("segments", "expected %d segments ending at %#x", index, position)
	}
	maxSpan, maxBytes := o.MaxSpan, o.MaxInitializedBytes
	if maxSpan == 0 {
		maxSpan = layout.DefaultMaxSpan
	}
	if maxBytes == 0 {
		maxBytes = layout.DefaultMaxBytes
	}
	if position-o.Base > maxSpan || initialized > maxBytes {
		a.report.add("limits", "source-derived placements exceed requested span or byte budget")
	}
}

func (a *auditContext) checkPlacement(index, unit, section int, at uint64, s object.Section) {
	got := a.image.Segments[index]
	if got.Unit != unit || got.Section != section || got.Name != s.Name || got.Kind != s.Kind ||
		got.Address != at || got.Size != s.Size || got.Align != s.Align {
		a.report.add("segments", "segment %d differs from unit %d section %d %s at %#x", index, unit, section, s.Name, at)
	}
}

func (a *auditContext) indexRecords() {
	for n, s := range a.image.Segments {
		a.sections[layout.SectionRef{Unit: s.Unit, Section: s.Section}] = n
	}
	for _, f := range a.image.Fixups {
		a.fixups[[2]int{f.Segment, int(f.Offset)}] = f
	}
}

func (a *auditContext) symbolAddress(ref resolver.Ref) (uint64, int, bool) {
	s := a.plan.Symbol(ref)
	n, ok := a.sections[layout.SectionRef{Unit: ref.Unit, Section: s.Section}]
	if !ok {
		return 0, 0, false
	}
	segment := a.image.Segments[n]
	if uint64(s.Offset)+uint64(s.Size) > uint64(segment.Size) {
		return 0, 0, false
	}
	return segment.Address + uint64(s.Offset), n, true
}

func (a *auditContext) checkExports() {
	globals := a.liveGlobals()
	if len(globals) != len(a.image.Exports) {
		a.report.add("exports", "image count differs from retained global definitions (%d expected, %d found)",
			len(globals), len(a.image.Exports))
	}
	for _, name := range globals {
		ref := a.plan.Definitions[name]
		address, index, placed := a.symbolAddress(ref)
		actual, present := a.image.Export(name)
		s := a.plan.Symbol(ref)
		if !placed || !present || actual.Segment != index || actual.Address != address ||
			actual.Size != s.Size || actual.Binding != s.Binding || actual.Offset != s.Offset {
			a.report.add("exports", "export %q differs from selected definition", name)
		}
	}
}

func (a *auditContext) checkBytes() {
	expectedCount := 0
	for ui, u := range a.plan.Units {
		bySection := make([][]object.Relocation, len(u.Object.Sections))
		for _, r := range u.Object.Relocations {
			bySection[r.Section] = append(bySection[r.Section], r)
		}
		for section, o := range u.Object.Sections {
			if !a.sectionLive(ui, section) {
				continue
			}
			expectedCount += len(bySection[section])
			index, found := a.sections[layout.SectionRef{Unit: ui, Section: section}]
			if found {
				a.checkSection(ui, index, o, bySection[section])
			}
		}
	}
	if expectedCount != len(a.image.Fixups) {
		a.report.add("fixups", "expected %d source relocations in live sections, found %d", expectedCount, len(a.image.Fixups))
	}
}

func (a *auditContext) checkSection(unit, index int, o object.Section, relocs []object.Relocation) {
	linked := a.image.Segments[index]
	if len(o.Data) != len(linked.Data) {
		a.report.add("bytes", "segment %d source byte count differs", index)
		return
	}
	sort.Slice(relocs, func(i, j int) bool { return relocs[i].Offset < relocs[j].Offset })
	constantMismatch := false
	pos := uint32(0)
	for _, r := range relocs {
		if !bytes.Equal(o.Data[pos:r.Offset], linked.Data[pos:r.Offset]) {
			constantMismatch = true
		}
		a.checkFixup(unit, index, linked, r)
		pos = r.Offset + r.Kind.Width()
	}
	if constantMismatch || !bytes.Equal(o.Data[pos:], linked.Data[pos:]) {
		a.report.add("bytes", "segment %d differs from source outside relocation fields", index)
	}
}

func (a *auditContext) checkFixup(unit, index int, segment image.Segment, r object.Relocation) {
	ref := resolver.Ref{Unit: unit, Symbol: r.Symbol}
	target, bound, err := a.plan.ResolveRef(ref)
	name := a.plan.Symbol(ref).Name
	if err != nil {
		a.report.add("fixups", "segment %d field %#x: %v", index, r.Offset, err)
		return
	}
	address := uint64(0)
	if bound {
		var placed bool
		address, _, placed = a.symbolAddress(target)
		if !placed {
			a.report.add("fixups", "segment %d field %#x target %q is absent", index, r.Offset, name)
			return
		}
	}
	place := segment.Address + uint64(r.Offset)
	stored := segment.Data[r.Offset:]
	actual := uint64(binary.LittleEndian.Uint32(stored))
	if r.Kind == object.Abs64 {
		actual = binary.LittleEndian.Uint64(stored)
	}
	value, valid := auditValue(r.Kind, address, r.Addend, place)
	fix, found := a.fixups[[2]int{index, int(r.Offset)}]
	if !valid || !found || fix.Target != address || fix.Unbound == bound || fix.Name != name ||
		fix.Kind != r.Kind || fix.Addend != r.Addend || fix.Place != place ||
		fix.Encoded != value || actual != value {
		a.report.add("fixups", "segment %d field %#x disagrees with source %s %q addend %d", index, r.Offset, r.Kind, name, r.Addend)
	}
}

// Fixed-width two's-complement arithmetic holds the full intermediate
// result, including positive unsigned addresses plus a negative addend.
func auditValue(k object.RelocKind, target uint64, addend int64, place uint64) (uint64, bool) {
	sign := uint64(0)
	if addend < 0 {
		sign = math.MaxUint64
	}
	lo, carry := bits.Add64(target, uint64(addend), 0)
	hi, _ := bits.Add64(0, sign, carry)
	switch k {
	case object.Abs32:
		return lo, hi == 0 && lo <= math.MaxUint32
	case object.Abs64:
		return lo, hi == 0
	case object.PC32:
		lo, borrow := bits.Sub64(lo, place, 0)
		hi, _ := bits.Sub64(hi, 0, borrow)
		lo, borrow = bits.Sub64(lo, 4, 0)
		hi, _ = bits.Sub64(hi, 0, borrow)
		positive := hi == 0 && lo <= math.MaxInt32
		negative := hi == math.MaxUint64 && lo >= math.MaxUint64-math.MaxInt32
		return uint64(uint32(lo)), positive || negative
	default:
		return 0, false
	}
}
