package vm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"

	"linkparcel/image"
	"linkparcel/object"
)

const DefaultMemoryBytes = 128 << 20

type Access string

const (
	Read    Access = "read"
	Write   Access = "write"
	Execute Access = "execute"
)

type AccessError struct {
	Access  Access
	Address uint64
	Size    uint64
	Reason  string
}

func (e *AccessError) Error() string {
	return fmt.Sprintf("%s %#x+%d: %s", e.Access, e.Address, e.Size, e.Reason)
}

type Region struct {
	Name    string      `json:"name"`
	Unit    int         `json:"unit"`
	Kind    object.Kind `json:"kind"`
	Address uint64      `json:"address"`
	Size    uint32      `json:"size"`
}

type memoryRegion struct {
	Region
	data []byte
}

type Memory struct {
	regions []memoryRegion
}

func newMemory(i *image.Image, limit uint64) (*Memory, error) {
	if limit == 0 {
		limit = DefaultMemoryBytes
	}
	var total uint64
	for _, s := range i.Segments {
		total += uint64(s.Size)
		if total > limit {
			return nil, errors.New("loaded memory exceeds limit")
		}
	}
	m := &Memory{}
	for _, s := range i.Segments {
		if s.Size == 0 {
			continue
		}
		data := make([]byte, s.Size)
		copy(data, s.Data)
		m.regions = append(m.regions, memoryRegion{
			Region: Region{Name: s.Name, Unit: s.Unit, Kind: s.Kind, Address: s.Address, Size: s.Size},
			data:   data,
		})
	}
	return m, nil
}

func (m *Memory) Regions() []Region {
	out := make([]Region, 0, len(m.regions))
	for _, r := range m.regions {
		out = append(out, r.Region)
	}
	return out
}

func permits(access Access, kind object.Kind) bool {
	switch access {
	case Execute:
		return kind == object.Code
	case Read:
		return kind == object.ROData || kind == object.Data || kind == object.BSS
	case Write:
		return kind == object.Data || kind == object.BSS
	}
	return false
}

func (m *Memory) span(address, size uint64, access Access) ([]byte, error) {
	n := sort.Search(len(m.regions), func(i int) bool {
		r := m.regions[i]
		return r.Address+uint64(r.Size) > address
	})
	if size == 0 || n == len(m.regions) || m.regions[n].Address > address {
		return nil, &AccessError{Access: access, Address: address, Size: size, Reason: "address is unmapped"}
	}
	region := m.regions[n]
	offset := address - region.Address
	if size > uint64(region.Size)-offset {
		return nil, &AccessError{Access: access, Address: address, Size: size, Reason: "access crosses a segment boundary"}
	}
	if !permits(access, region.Kind) {
		return nil, &AccessError{Access: access, Address: address, Size: size, Reason: "segment does not permit access"}
	}
	return region.data[offset : offset+size], nil
}

func (m *Memory) Read(address uint64, length uint32) ([]byte, error) {
	b, err := m.span(address, uint64(length), Read)
	if err != nil {
		return nil, err
	}
	return bytes.Clone(b), nil
}

func (m *Memory) readNumber(address uint64, width uint64) (uint64, error) {
	b, err := m.span(address, width, Read)
	if err != nil {
		return 0, err
	}
	if width == 1 {
		return uint64(b[0]), nil
	}
	return binary.LittleEndian.Uint64(b), nil
}

type WriteRecord struct {
	Address uint64 `json:"address"`
	Width   uint8  `json:"width"`
	Before  uint64 `json:"before"`
	After   uint64 `json:"after"`
}

func (m *Memory) writeNumber(address uint64, width uint64, value uint64) (*WriteRecord, error) {
	b, err := m.span(address, width, Write)
	if err != nil {
		return nil, err
	}
	rec := &WriteRecord{Address: address, Width: uint8(width), After: value}
	if width == 1 {
		rec.Before = uint64(b[0])
		rec.After = uint64(byte(value))
		b[0] = byte(value)
	} else {
		rec.Before = binary.LittleEndian.Uint64(b)
		binary.LittleEndian.PutUint64(b, value)
	}
	return rec, nil
}

func (m *Memory) instruction(address uint64) (object.DecodedInstruction, error) {
	op, err := m.span(address, 1, Execute)
	if err != nil {
		return object.DecodedInstruction{}, err
	}
	size, err := object.InstructionSize(object.Opcode(op[0]))
	if err != nil {
		return object.DecodedInstruction{}, err
	}
	bytes, err := m.span(address, uint64(size), Execute)
	if err != nil {
		return object.DecodedInstruction{}, err
	}
	return object.DecodeInstruction(bytes)
}
