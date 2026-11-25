package object

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var Magic = [4]byte{'L', 'P', 'O', '1'}

const (
	objectHeader   = 20
	sectionRecord  = 20
	symbolRecord   = 20
	relocRecord    = 24
	MaxEncodedSize = MaxObjectSize + 32<<20
)

type nameTable struct {
	offsets map[string]uint32
	bytes   []byte
}

func newNameTable() nameTable {
	return nameTable{offsets: make(map[string]uint32)}
}

func (t *nameTable) add(s string) uint32 {
	if off, found := t.offsets[s]; found {
		return off
	}
	off := uint32(len(t.bytes))
	t.offsets[s] = off
	t.bytes = append(t.bytes, byte(len(s)))
	t.bytes = append(t.bytes, s...)
	return off
}

func Encode(o *Object) ([]byte, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	table := newNameTable()
	name := table.add(o.Name)
	for _, s := range o.Sections {
		table.add(s.Name)
	}
	for _, s := range o.Symbols {
		table.add(s.Name)
	}
	var out bytes.Buffer
	out.Write(Magic[:])
	word(&out, name)
	word(&out, uint32(len(o.Sections)))
	word(&out, uint32(len(o.Symbols)))
	word(&out, uint32(len(o.Relocations)))
	for _, s := range o.Sections {
		word(&out, table.offsets[s.Name])
		word(&out, kindCode(s.Kind))
		word(&out, s.Align)
		word(&out, s.Size)
		word(&out, uint32(len(s.Data)))
	}
	for _, s := range o.Symbols {
		word(&out, table.offsets[s.Name])
		word(&out, bindingCode(s.Binding))
		word(&out, uint32(int32(s.Section)))
		word(&out, s.Offset)
		word(&out, s.Size)
	}
	for _, r := range o.Relocations {
		word(&out, uint32(r.Section))
		word(&out, r.Offset)
		word(&out, uint32(r.Symbol))
		word(&out, relocationCode(r.Kind))
		out.Write(binary.LittleEndian.AppendUint64(nil, uint64(r.Addend)))
	}
	word(&out, uint32(len(table.bytes)))
	out.Write(table.bytes)
	for _, s := range o.Sections {
		out.Write(s.Data)
	}
	return out.Bytes(), nil
}

func word(w *bytes.Buffer, v uint32) {
	w.Write(binary.LittleEndian.AppendUint32(nil, v))
}

var sectionKinds = []Kind{"", Code, ROData, Data, BSS}
var bindings = []Binding{"", Local, Strong, Weak}
var relocations = []RelocKind{"", Abs32, Abs64, PC32}

func kindCode(v Kind) uint32            { return tableCode(sectionKinds, v) }
func bindingCode(v Binding) uint32      { return tableCode(bindings, v) }
func relocationCode(v RelocKind) uint32 { return tableCode(relocations, v) }

func tableCode[T ~string](values []T, v T) uint32 {
	for i, value := range values {
		if value == v {
			return uint32(i)
		}
	}
	return 0
}

func tableValue[T ~string](values []T, i uint32) T {
	if i >= uint32(len(values)) {
		return ""
	}
	return values[i]
}

type cursor struct {
	data   []byte
	offset int
}

func (c *cursor) take(n uint64) ([]byte, error) {
	if n > uint64(len(c.data)-c.offset) {
		return nil, io.ErrUnexpectedEOF
	}
	p := c.data[c.offset : c.offset+int(n)]
	c.offset += int(n)
	return p, nil
}

func (c *cursor) word() (uint32, error) {
	b, err := c.take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func words(b []byte, indices ...int) []uint32 {
	result := make([]uint32, len(indices))
	for i, index := range indices {
		result[i] = binary.LittleEndian.Uint32(b[index*4:])
	}
	return result
}

func Decode(data []byte) (*Object, error) {
	if len(data) > MaxEncodedSize {
		return nil, errors.New("object exceeds encoded limit")
	}
	c := cursor{data: data}
	header, err := c.take(objectHeader)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(header[:4], Magic[:]) {
		return nil, errors.New("bad object magic")
	}
	meta := words(header, 1, 2, 3, 4)
	if meta[1] > MaxSections || meta[2] > MaxSymbols || meta[3] > MaxRelocations {
		return nil, errors.New("object table count exceeds limit")
	}
	st, err := c.take(uint64(meta[1]) * sectionRecord)
	if err != nil {
		return nil, err
	}
	sy, err := c.take(uint64(meta[2]) * symbolRecord)
	if err != nil {
		return nil, err
	}
	r, err := c.take(uint64(meta[3]) * relocRecord)
	if err != nil {
		return nil, err
	}
	length, err := c.word()
	if err != nil {
		return nil, err
	}
	names, err := c.take(uint64(length))
	if err != nil {
		return nil, err
	}
	table, err := readNames(names)
	if err != nil {
		return nil, err
	}
	name, err := lookupName(table, meta[0])
	if err != nil {
		return nil, err
	}
	o := &Object{Name: name}
	if err := decodeSections(o, &c, st, table); err != nil {
		return nil, err
	}
	if err := decodeSymbols(o, sy, table); err != nil {
		return nil, err
	}
	decodeRelocations(o, r)
	if c.offset != len(data) {
		return nil, errors.New("trailing bytes after object")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	return o, nil
}

func readNames(data []byte) (map[uint32]string, error) {
	names := make(map[uint32]string)
	c := cursor{data: data}
	for c.offset < len(data) {
		if len(names) >= MaxSections+MaxSymbols+1 {
			return nil, errors.New("object name count exceeds limit")
		}
		off := uint32(c.offset)
		size := uint64(data[c.offset])
		c.offset++
		name, err := c.take(size)
		if err != nil {
			return nil, fmt.Errorf("truncated name at %#x: %w", off, err)
		}
		if err := CheckName(string(name)); err != nil {
			return nil, fmt.Errorf("invalid name at %#x: %w", off, err)
		}
		names[off] = string(name)
	}
	return names, nil
}

func lookupName(names map[uint32]string, key uint32) (string, error) {
	if s, found := names[key]; found {
		return s, nil
	}
	return "", fmt.Errorf("name offset %#x is not a name boundary", key)
}

func decodeSections(o *Object, c *cursor, records []byte, names map[uint32]string) error {
	for len(records) != 0 {
		fields := words(records, 0, 1, 2, 3, 4)
		records = records[sectionRecord:]
		name, err := lookupName(names, fields[0])
		if err != nil {
			return err
		}
		if fields[4] > MaxSectionSize {
			return errors.New("section data exceeds limit")
		}
		data, err := c.take(uint64(fields[4]))
		if err != nil {
			return fmt.Errorf("section %q data: %w", name, err)
		}
		o.Sections = append(o.Sections, Section{
			Name: name, Kind: tableValue(sectionKinds, fields[1]),
			Align: fields[2], Size: fields[3], Data: bytes.Clone(data),
		})
	}
	return nil
}

func decodeSymbols(o *Object, records []byte, names map[uint32]string) error {
	for len(records) != 0 {
		fields := words(records, 0, 1, 2, 3, 4)
		records = records[symbolRecord:]
		name, err := lookupName(names, fields[0])
		if err != nil {
			return err
		}
		o.Symbols = append(o.Symbols, Symbol{
			Name: name, Binding: tableValue(bindings, fields[1]),
			Section: int(int32(fields[2])), Offset: fields[3], Size: fields[4],
		})
	}
	return nil
}

func decodeRelocations(o *Object, records []byte) {
	for len(records) != 0 {
		fields := words(records, 0, 1, 2, 3)
		r := Relocation{
			Section: int(fields[0]), Offset: fields[1], Symbol: int(fields[2]),
			Kind:   tableValue(relocations, fields[3]),
			Addend: int64(binary.LittleEndian.Uint64(records[16:])),
		}
		o.Relocations = append(o.Relocations, r)
		records = records[relocRecord:]
	}
}

func DecodeJSON(in io.Reader) (*Object, error) {
	var o Object
	decoder := json.NewDecoder(io.LimitReader(in, MaxEncodedSize+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&o); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected exactly one JSON object")
	}
	if err := o.Validate(); err != nil {
		return nil, err
	}
	return &o, nil
}

func EncodeJSON(out io.Writer, o *Object) error {
	if err := o.Validate(); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(o)
}
