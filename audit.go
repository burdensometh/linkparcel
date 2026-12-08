package linkparcel

import (
	"fmt"

	"linkparcel/image"
	"linkparcel/layout"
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
	image  *image.Image
	plan   *resolver.Plan
	report *AuditReport
}

// Audit checks an existing image against its inputs. It reproduces resolution
// and the relaxed layout (including branch shortening and final offsets) and
// compares identities, geometry, exports, applied fixups and payload bytes.
func Audit(i *image.Image, inputs []resolver.Input, options Options) (AuditReport, error) {
	if err := i.Validate(); err != nil {
		return AuditReport{}, err
	}
	entry, roots := options.symbols()
	p, err := resolver.Resolve(inputs, roots)
	if err != nil {
		return AuditReport{}, fmt.Errorf("resolve audit inputs: %w", err)
	}
	report := AuditReport{
		Units: len(i.Units), Segments: len(i.Segments), Exports: len(i.Exports),
		Fixups: len(i.Fixups), Issues: make([]AuditIssue, 0),
	}
	a := &auditContext{image: i, plan: p, report: &report}
	if i.EntrySymbol != entry {
		report.add("entry", "image entry %q differs from requested %q", i.EntrySymbol, entry)
	}
	a.checkOrigins()

	expected, err := layout.Build(p, options.Layout)
	if err != nil {
		return AuditReport{}, fmt.Errorf("rebuild expected layout from inputs: %w", err)
	}
	a.checkLayout(expected)
	a.checkExports(expected, entry)
	a.checkFixups(expected)
	a.checkBytes(expected)
	return report, nil
}

func refEqual(a, b *resolver.Ref) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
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
			a.report.add("extractions", "extraction event %d disagrees with selection history", j)
		}
	}
}

func (a *auditContext) checkLayout(expected *layout.Result) {
	got := a.image
	if got.Base != expected.Base {
		a.report.add("base", "image base %#x differs from expected %#x", got.Base, expected.Base)
	}
	if got.End != expected.End {
		a.report.add("segments", "image end %#x differs from relaxed layout end %#x", got.End, expected.End)
	}
	if len(got.Segments) != len(expected.Placements) {
		a.report.add("segments", "image has %d segments, expected %d", len(got.Segments), len(expected.Placements))
	}
	for k, want := range expected.Placements {
		if k >= len(got.Segments) {
			break
		}
		s := got.Segments[k]
		if s.Unit != want.Ref.Unit || s.Section != want.Ref.Section ||
			s.Name != want.Name || s.Kind != want.Kind || s.Align != want.Alignment ||
			s.Address != want.Address || s.Size != want.Size || s.FileSize != uint32(len(want.Data)) {
			a.report.add("segments", "segment %d differs from unit %d section %d %s at %#x (expected size %d file %d)",
				k, want.Ref.Unit, want.Ref.Section, want.Name, want.Address, want.Size, len(want.Data))
		}
	}
}

func (a *auditContext) checkExports(expected *layout.Result, entry string) {
	if len(a.plan.Definitions) != len(a.image.Exports) {
		a.report.add("exports", "image has %d exports, selected global definitions have %d",
			len(a.image.Exports), len(a.plan.Definitions))
	}
	wantByName := make(map[string]layout.Address, len(expected.Globals))
	for _, g := range expected.Globals {
		wantByName[g.Name] = g
	}
	for _, name := range a.plan.Globals() {
		want, ok := wantByName[name]
		if !ok {
			a.report.add("exports", "expected export %q missing from rebuilt layout", name)
			continue
		}
		s := a.plan.Symbol(a.plan.Definitions[name])
		actual, present := a.image.Export(name)
		if !present {
			a.report.add("exports", "export %q missing from image", name)
			continue
		}
		if actual.Segment != want.Placement || actual.Address != want.Address ||
			actual.Offset != want.Offset || actual.Size != s.Size || actual.Binding != s.Binding {
			a.report.add("exports", "export %q differs: image segment=%d addr=%#x offset=%#x size=%d binding=%s; "+
				"expected segment=%d addr=%#x offset=%#x size=%d binding=%s",
				name, actual.Segment, actual.Address, actual.Offset, actual.Size, actual.Binding,
				want.Placement, want.Address, want.Offset, s.Size, s.Binding)
		}
		if name == entry && a.image.Entry != want.Address {
			a.report.add("entry", "entry %q address %#x differs from final symbol address %#x",
				name, a.image.Entry, want.Address)
		}
	}
}

func (a *auditContext) checkFixups(expected *layout.Result) {
	if len(expected.Patches) != len(a.image.Fixups) {
		a.report.add("fixups", "rebuilt layout applied %d fixups, image records %d",
			len(expected.Patches), len(a.image.Fixups))
	}
	got := make(map[[2]int]image.Fixup, len(a.image.Fixups))
	for _, f := range a.image.Fixups {
		got[[2]int{f.Segment, int(f.Offset)}] = f
	}
	for _, want := range expected.Patches {
		key := [2]int{want.Placement, int(want.Offset)}
		f, found := got[key]
		if !found {
			a.report.add("fixups", "segment %d+%#x %s %q missing from image fixup table",
				want.Placement, want.Offset, want.Kind, want.Name)
			continue
		}
		var target uint64
		unbound := want.Target == nil
		if want.Target != nil {
			target = want.Address
		}
		if f.Kind != want.Kind || f.Name != want.Name || f.Target != target || f.Unbound != unbound ||
			f.Addend != want.Addend || f.Place != want.Place || f.Encoded != want.Encoded ||
			f.Segment != want.Placement || f.Offset != want.Offset {
			a.report.add("fixups", "segment %d+%#x disagrees with rebuilt %s %q addend=%d: "+
				"image {%s target=%#x unbound=%v place=%#x encoded=%#x}; expected {target=%#x unbound=%v place=%#x encoded=%#x}",
				want.Placement, want.Offset, want.Kind, want.Name, want.Addend,
				f.Kind, f.Target, f.Unbound, f.Place, f.Encoded,
				target, unbound, want.Place, want.Encoded)
		}
	}
}

func (a *auditContext) checkBytes(expected *layout.Result) {
	for k, want := range expected.Placements {
		if k >= len(a.image.Segments) {
			a.report.add("bytes", "segment %d payload missing from image", k)
			continue
		}
		got := a.image.Segments[k].Data
		if len(got) != len(want.Data) {
			a.report.add("bytes", "segment %d source-linked byte count %d differs from image %d",
				k, len(want.Data), len(got))
			continue
		}
		for i := range want.Data {
			if got[i] != want.Data[i] {
				a.report.add("bytes", "segment %d payload differs at final offset %#x", k, i)
				break
			}
		}
	}
}
