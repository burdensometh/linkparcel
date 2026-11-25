package archive

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"linkparcel/object"
)

var Magic = [4]byte{'L', 'P', 'A', '1'}

const (
	headerSize        = 16
	MaxDirectoryBytes = 100 << 20
	MaxEncodedSize    = MaxArchiveBytes + MaxDirectoryBytes + headerSize
)

func Encode(a *Archive) []byte {
	dir := appendName(nil, a.name)
	for _, m := range a.members {
		dir = appendName(dir, m.Name)
		dir = binary.LittleEndian.AppendUint32(dir, m.Offset)
		dir = binary.LittleEndian.AppendUint32(dir, m.Length)
		dir = append(dir, m.Digest[:]...)
	}
	for _, e := range a.exports {
		dir = appendName(dir, e.Name)
		dir = binary.LittleEndian.AppendUint32(dir, uint32(len(e.Providers)))
		for _, p := range e.Providers {
			dir = binary.LittleEndian.AppendUint32(dir, uint32(p.Member))
			if p.Binding == object.Strong {
				dir = append(dir, 1)
			} else {
				dir = append(dir, 2)
			}
		}
	}
	out := make([]byte, 0, headerSize+len(dir)+len(a.payload))
	out = append(out, Magic[:]...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(a.members)))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(a.exports)))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(dir)))
	out = append(out, dir...)
	out = append(out, a.payload...)
	return out
}

func appendName(dst []byte, name string) []byte {
	dst = append(dst, byte(len(name)))
	return append(dst, name...)
}

type directory struct {
	remaining []byte
}

func (r *directory) take(n int) ([]byte, error) {
	if n > len(r.remaining) {
		return nil, io.ErrUnexpectedEOF
	}
	out := r.remaining[:n]
	r.remaining = r.remaining[n:]
	return out, nil
}

func (r *directory) name() (string, error) {
	size, err := r.take(1)
	if err != nil {
		return "", err
	}
	b, err := r.take(int(size[0]))
	if err != nil {
		return "", err
	}
	name := string(b)
	return name, object.CheckName(name)
}

func Decode(data []byte) (*Archive, error) {
	if len(data) < headerSize || !bytes.Equal(data[:4], Magic[:]) {
		return nil, errors.New("bad archive magic or incomplete header")
	}
	mc := binary.LittleEndian.Uint32(data[4:])
	ec := binary.LittleEndian.Uint32(data[8:])
	dc := binary.LittleEndian.Uint32(data[12:])
	if mc > MaxMembers || ec > MaxIndexEntries || dc > MaxDirectoryBytes {
		return nil, errors.New("archive directory exceeds limits")
	}
	if uint64(dc) > uint64(len(data)-headerSize) {
		return nil, io.ErrUnexpectedEOF
	}
	end := headerSize + int(dc)
	if len(data)-end > MaxArchiveBytes {
		return nil, errors.New("archive payload exceeds limit")
	}
	dir := directory{remaining: data[headerSize:end]}
	name, err := dir.name()
	if err != nil {
		return nil, fmt.Errorf("archive name: %w", err)
	}
	members, err := dir.members(int(mc), len(data)-end)
	if err != nil {
		return nil, err
	}
	exports, err := dir.exports(int(ec), len(members))
	if err != nil {
		return nil, err
	}
	if len(dir.remaining) != 0 {
		return nil, errors.New("trailing bytes in archive directory")
	}
	out := &Archive{name: name, members: members, exports: exports, payload: bytes.Clone(data[end:])}
	out.prepare()
	return out, nil
}

func (r *directory) members(count, payloadSize int) ([]Member, error) {
	members := make([]Member, 0, count)
	seen := make(map[string]bool, count)
	expected := uint64(0)
	for i := 0; i < count; i++ {
		name, err := r.name()
		if err != nil {
			return nil, fmt.Errorf("member %d name: %w", i, err)
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate archive member %q", name)
		}
		seen[name] = true
		b, err := r.take(40)
		if err != nil {
			return nil, fmt.Errorf("member %q: %w", name, err)
		}
		m := Member{
			Name:   name,
			Offset: binary.LittleEndian.Uint32(b),
			Length: binary.LittleEndian.Uint32(b[4:]),
		}
		copy(m.Digest[:], b[8:])
		if uint64(m.Offset) != expected || m.Length == 0 || m.Length > object.MaxEncodedSize {
			return nil, fmt.Errorf("member %q has invalid extent", name)
		}
		expected += uint64(m.Length)
		if expected > uint64(payloadSize) {
			return nil, fmt.Errorf("member %q exceeds archive payload", name)
		}
		members = append(members, m)
	}
	if expected != uint64(payloadSize) {
		return nil, errors.New("archive payload has unindexed bytes")
	}
	return members, nil
}

func (r *directory) exports(count, members int) ([]Export, error) {
	exports := make([]Export, 0, count)
	previous := ""
	total := uint64(0)
	for i := 0; i < count; i++ {
		name, err := r.name()
		if err != nil {
			return nil, fmt.Errorf("export %d name: %w", i, err)
		}
		if name <= previous {
			return nil, fmt.Errorf("archive export %q out of order", name)
		}
		previous = name
		data, err := r.take(4)
		if err != nil {
			return nil, err
		}
		count := binary.LittleEndian.Uint32(data)
		total += uint64(count)
		if count == 0 || uint64(count) > uint64(members) || total > MaxIndexEntries {
			return nil, fmt.Errorf("export %q has invalid provider count", name)
		}
		providers, err := r.providers(int(count), members)
		if err != nil {
			return nil, fmt.Errorf("export %q: %w", name, err)
		}
		exports = append(exports, Export{Name: name, Providers: providers})
	}
	return exports, nil
}

func (r *directory) providers(count, members int) ([]Provider, error) {
	data, err := r.take(count * 5)
	if err != nil {
		return nil, err
	}
	out := make([]Provider, 0, count)
	last := -1
	for len(data) > 0 {
		member := binary.LittleEndian.Uint32(data)
		if uint64(member) >= uint64(members) || int(member) <= last {
			return nil, errors.New("provider index out of bounds or order")
		}
		p := Provider{Member: int(member)}
		switch data[4] {
		case 1:
			p.Binding = object.Strong
		case 2:
			p.Binding = object.Weak
		default:
			return nil, errors.New("unknown archive provider binding")
		}
		out = append(out, p)
		last = p.Member
		data = data[5:]
	}
	return out, nil
}
