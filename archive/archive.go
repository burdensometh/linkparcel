package archive

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"sort"

	"linkparcel/object"
)

const (
	MaxMembers      = 4096
	MaxArchiveBytes = 128 << 20
	MaxIndexEntries = 1 << 18
)

type Member struct {
	Name   string   `json:"name"`
	Offset uint32   `json:"offset"`
	Length uint32   `json:"length"`
	Digest [32]byte `json:"digest"`
}

type Provider struct {
	Member  int            `json:"member"`
	Binding object.Binding `json:"binding"`
}

type Export struct {
	Name      string     `json:"name"`
	Providers []Provider `json:"providers"`
}

type Archive struct {
	name     string
	members  []Member
	exports  []Export
	byName   map[string]int
	byMember [][]string
	payload  []byte
}

type Input struct {
	Name   string
	Object *object.Object
}

func New(name string, inputs []Input) (*Archive, error) {
	if err := object.CheckName(name); err != nil {
		return nil, fmt.Errorf("archive name: %w", err)
	}
	if len(inputs) > MaxMembers {
		return nil, fmt.Errorf("archive member limit exceeded")
	}
	a := &Archive{name: name}
	index := make(map[string][]Provider)
	seen := make(map[string]bool, len(inputs))
	indexCount := 0
	for i, in := range inputs {
		if err := object.CheckName(in.Name); err != nil {
			return nil, fmt.Errorf("archive member %d: %w", i, err)
		}
		if seen[in.Name] {
			return nil, fmt.Errorf("duplicate archive member %q", in.Name)
		}
		seen[in.Name] = true
		data, err := object.Encode(in.Object)
		if err != nil {
			return nil, fmt.Errorf("member %q: %w", in.Name, err)
		}
		if len(data) > MaxArchiveBytes-len(a.payload) {
			return nil, fmt.Errorf("archive payload limit exceeded")
		}
		a.members = append(a.members, Member{
			Name: in.Name, Offset: uint32(len(a.payload)),
			Length: uint32(len(data)), Digest: sha256.Sum256(data),
		})
		a.payload = append(a.payload, data...)
		for _, sym := range in.Object.DefinedGlobals() {
			def := in.Object.Symbols[sym]
			index[def.Name] = append(index[def.Name], Provider{Member: i, Binding: def.Binding})
			indexCount++
			if indexCount > MaxIndexEntries {
				return nil, fmt.Errorf("archive index limit exceeded")
			}
		}
	}
	for name, providers := range index {
		a.exports = append(a.exports, Export{Name: name, Providers: providers})
	}
	sort.Slice(a.exports, func(i, j int) bool {
		return a.exports[i].Name < a.exports[j].Name
	})
	a.prepare()
	return a, nil
}

func (a *Archive) prepare() {
	a.byName = make(map[string]int, len(a.exports))
	a.byMember = make([][]string, len(a.members))
	for i, e := range a.exports {
		a.byName[e.Name] = i
		for _, p := range e.Providers {
			a.byMember[p.Member] = append(a.byMember[p.Member], e.Name)
		}
	}
}

func (a *Archive) Name() string {
	return a.name
}

func (a *Archive) Members() []Member {
	return append([]Member(nil), a.members...)
}

func (a *Archive) Member(index int) (Member, bool) {
	if index >= 0 && index < len(a.members) {
		return a.members[index], true
	}
	return Member{}, false
}

func (a *Archive) Exports() []Export {
	out := make([]Export, len(a.exports))
	for i, e := range a.exports {
		out[i] = Export{Name: e.Name, Providers: append([]Provider(nil), e.Providers...)}
	}
	return out
}

func (a *Archive) Candidates(name string) []Provider {
	i, ok := a.byName[name]
	if !ok {
		return nil
	}
	return append([]Provider(nil), a.exports[i].Providers...)
}

func (a *Archive) Extract(index int) (*object.Object, error) {
	m, found := a.Member(index)
	if !found {
		return nil, fmt.Errorf("archive %q has no member %d", a.name, index)
	}
	data := a.payload[m.Offset : m.Offset+m.Length]
	if sha256.Sum256(data) != m.Digest {
		return nil, fmt.Errorf("archive %q member %q digest mismatch", a.name, m.Name)
	}
	o, err := object.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("archive %q member %q: %w", a.name, m.Name, err)
	}
	if err := a.verifyMemberIndex(index, o); err != nil {
		return nil, fmt.Errorf("archive %q member %q: %w", a.name, m.Name, err)
	}
	return o, nil
}

func (a *Archive) verifyMemberIndex(index int, o *object.Object) error {
	exports := a.byMember[index]
	globals := o.DefinedGlobals()
	if len(exports) != len(globals) {
		return fmt.Errorf("index member export count differs from object")
	}
	for _, i := range globals {
		sym := o.Symbols[i]
		e, exists := a.byName[sym.Name]
		if !exists {
			return fmt.Errorf("definition %q absent from index", sym.Name)
		}
		candidates := a.exports[e].Providers
		offset := sort.Search(len(candidates), func(j int) bool {
			return candidates[j].Member >= index
		})
		if offset == len(candidates) || candidates[offset].Member != index ||
			candidates[offset].Binding != sym.Binding {
			return fmt.Errorf("index provider mismatch for %q", sym.Name)
		}
	}
	return nil
}

func (a *Archive) Verify() error {
	for i := range a.members {
		if _, err := a.Extract(i); err != nil {
			return err
		}
	}
	return nil
}

func Equal(a, b *Archive) bool {
	return a.name == b.name && bytes.Equal(Encode(a), Encode(b))
}
