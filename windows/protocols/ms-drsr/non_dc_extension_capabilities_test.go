package msdrsr

import (
	"encoding/binary"
	"testing"
)

func TestDefaultNonDCBindOmitsExtendedCapabilities(t *testing.T) {
	ext := DefaultClientExtensions().ToExtensions()
	const capsOffset = 48
	if ext.Cb != 52 || len(ext.Rgb) != 52 {
		t.Fatalf("DRS bind extensions have cb=%d and %d payload bytes, want 52", ext.Cb, len(ext.Rgb))
	}
	if caps := binary.LittleEndian.Uint32(ext.Rgb[capsOffset:]); caps != 0 {
		t.Errorf("non-DC DRS bind advertises dwExtCaps=%#08x, want 0", caps)
	}
}
