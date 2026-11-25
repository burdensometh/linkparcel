package image

import (
	"bytes"
	"errors"
	"fmt"
	"sort"

	"linkparcel/resolver"
)

type Difference struct {
	Area   string `json:"area"`
	Key    string `json:"key"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

type Comparison struct {
	Count       int          `json:"count"`
	Omitted     int          `json:"omitted"`
	Differences []Difference `json:"differences"`
	limit       int
}

func (c *Comparison) difference(area, key, before, after string) {
	if before == after {
		return
	}
	c.Count++
	if len(c.Differences) == c.limit {
		c.Omitted++
		return
	}
	c.Differences = append(c.Differences, Difference{Area: area, Key: key, Before: before, After: after})
}

func Compare(before, after *Image, limit int) (Comparison, error) {
	if limit < 0 || limit > 10000 {
		return Comparison{}, errors.New("invalid image difference limit")
	}
	if err := before.Validate(); err != nil {
		return Comparison{}, fmt.Errorf("first image: %w", err)
	}
	if err := after.Validate(); err != nil {
		return Comparison{}, fmt.Errorf("second image: %w", err)
	}
	result := Comparison{limit: limit, Differences: make([]Difference, 0)}
	result.difference("address", "base", hexAddress(before.Base), hexAddress(after.Base))
	result.difference("address", "end", hexAddress(before.End), hexAddress(after.End))
	result.difference("address", "entry",
		fmt.Sprintf("%s@%#x", before.EntrySymbol, before.Entry),
		fmt.Sprintf("%s@%#x", after.EntrySymbol, after.Entry))
	compareUnitOrder(&result, before, after)
	compareExtractions(&result, before, after)
	compareSegments(&result, before, after)
	compareExports(&result, before, after)
	compareFixups(&result, before, after)
	return result, nil
}

func hexAddress(address uint64) string {
	return fmt.Sprintf("%#x", address)
}

func unitKey(o resolver.Origin) string {
	return fmt.Sprintf("%d:%d", o.Input, o.Member)
}

func describeOrigin(o resolver.Origin) string {
	return fmt.Sprintf("%s %s", unitKey(o), o.Label)
}

func compareUnitOrder(out *Comparison, before, after *Image) {
	for n := 0; n < max(len(before.Units), len(after.Units)); n++ {
		a, b := "", ""
		if n < len(before.Units) {
			a = describeOrigin(before.Units[n])
		}
		if n < len(after.Units) {
			b = describeOrigin(after.Units[n])
		}
		out.difference("unit", fmt.Sprint(n), a, b)
	}
}

func compareExtractions(out *Comparison, before, after *Image) {
	description := func(extraction resolver.Extraction) string {
		from := "root"
		if ref := extraction.Demand.From; ref != nil {
			from = fmt.Sprintf("unit=%d symbol=%d", ref.Unit, ref.Symbol)
		}
		return fmt.Sprintf("%s demanded by %s => %s at unit %d",
			extraction.Demand.Name, from, describeOrigin(extraction.Origin), extraction.Unit)
	}
	for n := 0; n < max(len(before.Extractions), len(after.Extractions)); n++ {
		a, b := "", ""
		if n < len(before.Extractions) {
			a = description(before.Extractions[n])
		}
		if n < len(after.Extractions) {
			b = description(after.Extractions[n])
		}
		out.difference("extraction", fmt.Sprint(n), a, b)
	}
}

func sectionKey(i *Image, s Segment) string {
	return fmt.Sprintf("%s:%d", unitKey(i.Units[s.Unit]), s.Section)
}

type imageSegment struct {
	position int
	segment  Segment
}

func sectionIndex(i *Image) map[string]imageSegment {
	out := make(map[string]imageSegment, len(i.Segments))
	for n, s := range i.Segments {
		out[sectionKey(i, s)] = imageSegment{position: n, segment: s}
	}
	return out
}

func sortedUnion[T any](a, b map[string]T) []string {
	names := make([]string, 0, len(a)+len(b))
	for k := range a {
		names = append(names, k)
	}
	for k := range b {
		if _, found := a[k]; !found {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

func describeSegment(s imageSegment) string {
	p := s.segment
	return fmt.Sprintf("[%d] %s %s at %#x, alignment %d, file %d, memory %d",
		s.position, p.Name, p.Kind, p.Address, p.Align, p.FileSize, p.Size)
}

func compareSegments(out *Comparison, before, after *Image) {
	a, b := sectionIndex(before), sectionIndex(after)
	for _, key := range sortedUnion(a, b) {
		first, haveFirst := a[key]
		second, haveSecond := b[key]
		left, right := "", ""
		if haveFirst {
			left = describeSegment(first)
		}
		if haveSecond {
			right = describeSegment(second)
		}
		out.difference("segment", key, left, right)
		if haveFirst && haveSecond && !bytes.Equal(first.segment.Data, second.segment.Data) {
			at := firstDifference(first.segment.Data, second.segment.Data)
			out.difference("payload", fmt.Sprintf("%s+%#x", key, at),
				payloadWindow(first.segment.Data, at), payloadWindow(second.segment.Data, at))
		}
	}
}

func firstDifference(a, b []byte) int {
	for n := 0; n < min(len(a), len(b)); n++ {
		if a[n] != b[n] {
			return n
		}
	}
	return min(len(a), len(b))
}

func payloadWindow(data []byte, at int) string {
	return fmt.Sprintf("size=%d sha256=%s bytes=%x", len(data), sum(data), data[at:min(at+8, len(data))])
}

func compareExports(out *Comparison, before, after *Image) {
	makeIndex := func(i *Image) map[string]string {
		result := make(map[string]string, len(i.Exports))
		for _, x := range i.Exports {
			key := sectionKey(i, i.Segments[x.Segment])
			result[x.Name] = fmt.Sprintf("%s %#x (%s+%#x), size %d",
				x.Binding, x.Address, key, x.Offset, x.Size)
		}
		return result
	}
	a, b := makeIndex(before), makeIndex(after)
	for _, key := range sortedUnion(a, b) {
		out.difference("export", key, a[key], b[key])
	}
}

func compareFixups(out *Comparison, before, after *Image) {
	makeIndex := func(i *Image) map[string]string {
		result := make(map[string]string, len(i.Fixups))
		for n, f := range i.Fixups {
			section := sectionKey(i, i.Segments[f.Segment])
			key := fmt.Sprintf("%s+%08x", section, f.Offset)
			result[key] = fmt.Sprintf("[%d] %s %s, target=%#x absent=%t addend=%d place=%#x value=%#x",
				n, f.Kind, f.Name, f.Target, f.Unbound, f.Addend, f.Place, f.Encoded)
		}
		return result
	}
	a, b := makeIndex(before), makeIndex(after)
	for _, key := range sortedUnion(a, b) {
		out.difference("fixup", key, a[key], b[key])
	}
}
