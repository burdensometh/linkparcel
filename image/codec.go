package image

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"linkparcel/layout"
)

var Magic = [4]byte{'L', 'P', 'I', '1'}

const (
	headerSize       = 12
	MaxManifestBytes = 64 << 20
	MaxPayloadBytes  = layout.DefaultMaxBytes
	MaxEncodedSize   = MaxManifestBytes + MaxPayloadBytes + headerSize
	MaxExports       = 1 << 18
)

func Encode(i *Image) ([]byte, error) {
	if err := i.Validate(); err != nil {
		return nil, err
	}
	meta, err := json.Marshal(i.Manifest)
	if err != nil {
		return nil, err
	}
	if len(meta) > MaxManifestBytes {
		return nil, errors.New("image manifest exceeds limit")
	}
	total := 0
	for _, s := range i.Segments {
		total += len(s.Data)
	}
	out := make([]byte, 0, headerSize+len(meta)+total)
	out = append(out, Magic[:]...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(meta)))
	out = binary.LittleEndian.AppendUint32(out, uint32(total))
	out = append(out, meta...)
	for _, s := range i.Segments {
		out = append(out, s.Data...)
	}
	return out, nil
}

func Decode(data []byte) (*Image, error) {
	if len(data) < headerSize || !bytes.Equal(data[:4], Magic[:]) {
		return nil, errors.New("bad image magic or incomplete header")
	}
	ml := binary.LittleEndian.Uint32(data[4:])
	bl := binary.LittleEndian.Uint32(data[8:])
	if ml > MaxManifestBytes || bl > MaxPayloadBytes ||
		uint64(ml)+uint64(bl)+headerSize != uint64(len(data)) {
		return nil, errors.New("invalid image manifest or payload length")
	}
	end := headerSize + int(ml)
	i, err := decodeManifest(data[headerSize:end])
	if err != nil {
		return nil, err
	}
	payload := data[end:]
	for n := range i.Segments {
		s := &i.Segments[n]
		if uint64(s.FileSize) > uint64(len(payload)) {
			return nil, fmt.Errorf("segment %d exceeds payload", n)
		}
		s.Data = bytes.Clone(payload[:s.FileSize])
		payload = payload[s.FileSize:]
	}
	if len(payload) != 0 {
		return nil, errors.New("remaining bytes after image payload")
	}
	if err := i.Validate(); err != nil {
		return nil, err
	}
	return i, nil
}

func decodeManifest(meta []byte) (*Image, error) {
	var i Image
	d := json.NewDecoder(bytes.NewReader(meta))
	d.DisallowUnknownFields()
	if err := d.Decode(&i.Manifest); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	if err := d.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected one image manifest")
	}
	return &i, nil
}

func (i *Image) WriteManifest(out io.Writer) error {
	if err := i.Validate(); err != nil {
		return err
	}
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(i.Manifest)
}
