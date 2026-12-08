package image_test

import (
	"math"
	"testing"

	"linkparcel/image"
	"linkparcel/object"
)

func TestRebaseLayoutAddressesReappliesAlignment(t *testing.T) {
	segments := []image.Segment{
		{Align: 16, Size: 38},
		{Align: 16, Size: 19},
		{Align: 8, Size: 8},
	}
	got, end, err := image.LayoutAddresses(segments, 0x2001)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{0x2010, 0x2040, 0x2058}
	for n := range want {
		if got[n] != want[n] {
			t.Errorf("segment %d address = %#x, want %#x", n, got[n], want[n])
		}
	}
	if end != 0x2060 {
		t.Errorf("end = %#x, want %#x", end, 0x2060)
	}

	// A base already satisfying every alignment shifts the whole layout by
	// exactly the base delta, preserving the link-time gaps.
	got, end, err = image.LayoutAddresses(segments, 0x20000)
	if err != nil {
		t.Fatal(err)
	}
	wantAligned := []uint64{0x20000, 0x20030, 0x20048}
	for n := range wantAligned {
		if got[n] != wantAligned[n] {
			t.Errorf("aligned segment %d address = %#x, want %#x", n, got[n], wantAligned[n])
		}
	}
	if end != 0x20050 {
		t.Errorf("aligned end = %#x, want %#x", end, 0x20050)
	}
}

func TestRebaseLayoutAddressesOverflow(t *testing.T) {
	if _, _, err := image.LayoutAddresses([]image.Segment{{Align: 1, Size: 1}}, math.MaxUint64); err == nil {
		t.Fatal("expected address-space overflow error")
	}
	if _, _, err := image.LayoutAddresses([]image.Segment{{Align: object.MaxAlignment, Size: 0}}, math.MaxUint64); err == nil {
		t.Fatal("expected alignment overflow error")
	}
}
