package regf

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestHiveMutationsRefuseTruncatedBinData(t *testing.T) {
	complete := openWritable(t)
	for _, name := range []string{"First", "Second"} {
		if err := complete.CreateKey("", name); err != nil {
			t.Fatal(err)
		}
	}
	if err := complete.SetValue("", "Other", RegDword, le32(7)); err != nil {
		t.Fatal(err)
	}
	hive, err := complete.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(hive[40:44], 0x10000)

	for _, tc := range []struct {
		name string
		edit func(h *Hive) error
	}{
		{"set value", func(h *Hive) error {
			return h.SetValue("", "New", RegBinary, bytes.Repeat([]byte{0x41}, 4096))
		}},
		{"replace inline value", func(h *Hive) error { return h.SetValue("", "Other", RegDword, le32(8)) }},
		{"create key", func(h *Hive) error { return h.CreateKey("", "New") }},
		{"delete value", func(h *Hive) error { return h.DeleteValue("", "Other") }},
		{"delete key", func(h *Hive) error { return h.DeleteKey("", "First") }},
		{"grow bin area", func(h *Hive) error {
			_, err := h.growForCell(64)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, err := OpenBytes(bytes.Clone(hive))
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.edit(h); err == nil || !strings.Contains(err.Error(), "hive bin data exceeds file size") {
				t.Errorf("edit result = %v, want an extent error", err)
			}
			after, err := h.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, hive) {
				t.Fatal("edit changed the hive despite its truncated extent")
			}
		})
	}
}

func TestHiveGrowthPreservesBytesAfterTheDeclaredBins(t *testing.T) {
	trailer := bytes.Repeat([]byte{0x31, 0x65, 0x22, 0x74}, 64)
	hive := append(buildTxlogHive(0x11111111), trailer...)
	h, err := OpenBytes(hive)
	if err != nil {
		t.Fatal(err)
	}
	originalBins := h.BaseBlock().HiveBinsDataSize
	data := bytes.Repeat([]byte{0x42}, 900)
	if err := h.SetValue("", "New", RegBinary, data); err != nil {
		t.Fatal(err)
	}
	output, err := h.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	end := baseBlockSize + int(h.BaseBlock().HiveBinsDataSize)
	if end > len(output) || !bytes.Equal(output[end:], trailer) {
		t.Error("growth changed the bytes following the declared bins")
	}
	at := baseBlockSize + int(originalBins)
	var bin HiveBin
	if _, err := bin.Unmarshal(output[at:]); err != nil || bin.Offset != originalBins {
		t.Errorf("new hive bin is missing from offset %#x, got %#x and error %v", originalBins, bin.Offset, err)
	}

	saved, err := OpenBytes(output)
	if err != nil {
		t.Fatal(err)
	}
	if typ, got := mustGet(t, saved, "", "New"); typ != RegBinary || !bytes.Equal(got, data) {
		t.Fatal("new value did not survive reopening")
	}
	if typ, got := mustGet(t, saved, "", "Val"); typ != RegDword || !bytes.Equal(got, le32(0x11111111)) {
		t.Fatal("original value changed")
	}
}

func TestHiveMutationsRefuseARealBinPastTheDeclaredExtent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		spareSize   int
		secondBytes uint32
		wantError   string
	}{
		{"omitted bin", 0x700, 0, "hive bin follows the declared extent"},
		{"split bin", 0x1400, 0x1000, "hive bin crosses the declared extent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := openWritable(t)
			firstBinSize := h.BaseBlock().HiveBinsDataSize
			spare, err := h.growForCell(tc.spareSize)
			if err != nil {
				t.Fatal(err)
			}
			original := bytes.Repeat([]byte{0x7f}, 100)
			if err := h.SetValue("", "Val", RegBinary, original); err != nil {
				t.Fatal(err)
			}
			h.freeCell(spare)
			raw, err := h.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			// The value's live data still sits in the second physical bin.
			binary.LittleEndian.PutUint32(raw[40:44], firstBinSize+tc.secondBytes)
			opened, err := OpenBytes(bytes.Clone(raw))
			if err != nil {
				t.Fatal(err)
			}
			if _, got := mustGet(t, opened, "", "Val"); !bytes.Equal(got, original) {
				t.Fatal("fixture's original value is missing")
			}
			if err := opened.SetValue("", "Added", RegBinary, bytes.Repeat([]byte{0x42}, 900)); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Errorf("edit result = %v, want error containing %q", err, tc.wantError)
			}
			after, err := opened.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, raw) {
				t.Error("edit changed the hive despite its undeclared bin")
			}
			if _, got := mustGet(t, opened, "", "Val"); !bytes.Equal(got, original) {
				t.Error("edit changed the original value")
			}
		})
	}
}

func TestHiveMutationsRefuseInvalidHeadersInTheDeclaredBins(t *testing.T) {
	for _, tc := range []struct {
		name      string
		word      int
		wantError string
	}{
		{"missing signature", 0, "invalid bin at offset 0"},
		{"zero size", 8, "invalid hive bin size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTxlogHive(0x11111111)
			word := baseBlockSize + tc.word
			binary.LittleEndian.PutUint32(raw[word:word+4], 0)
			h, err := OpenBytes(bytes.Clone(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := h.SetValue("", "New", RegDword, le32(7)); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Errorf("edit result = %v, want error containing %q", err, tc.wantError)
			}
			after, err := h.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, raw) {
				t.Error("edit changed the hive despite its invalid bin header")
			}
		})
	}
}
