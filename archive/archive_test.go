package archive

import (
	"bytes"
	"strings"
	"testing"

	"linkparcel/object"
)

func TestLazyArchiveVerification(t *testing.T) {
	o, err := object.Assemble("mem", strings.NewReader(".section text code 1\n.global start\nstart:\nhalt"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := New("lib", []Input{{Name: "mem", Object: o}})
	if err != nil {
		t.Fatal(err)
	}
	data := Encode(a)
	other, err := Decode(data)
	if err != nil || !bytes.Equal(data, Encode(other)) {
		t.Fatalf("round trip %v", err)
	}
	if err := other.Verify(); err != nil {
		t.Fatal(err)
	}
	candidates := other.Candidates("start")
	if len(candidates) != 1 || candidates[0].Binding != object.Strong {
		t.Fatalf("bad index %+v", candidates)
	}
	data[len(data)-1] ^= 1
	bad, err := Decode(data)
	if err != nil {
		t.Fatalf("directory open should remain independent: %v", err)
	}
	if err := bad.Verify(); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("expected member checksum failure, got %v", err)
	}
}
