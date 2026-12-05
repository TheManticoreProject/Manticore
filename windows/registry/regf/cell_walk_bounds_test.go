package regf

import (
	"encoding/binary"
	"testing"
)

func TestRecoverDeletedValuesSkipsOversizedCell(t *testing.T) {
	h, malformed := hiveWithCellSpace(t)
	later, err := h.growForCell(64)
	if err != nil {
		t.Fatal(err)
	}
	writeRecoverableValue(t, h, later)
	h.setCellSize(malformed, 0x7ffffff8)

	assertRecoverableValue(t, h)
}

func TestRecoverDeletedValuesBoundsOversizedBin(t *testing.T) {
	h, earlier := hiveWithCellSpace(t)
	writeRecoverableValue(t, h, earlier)

	binStart := h.BaseBlock().HiveBinsDataSize
	if _, err := h.growForCell(64); err != nil {
		t.Fatal(err)
	}
	// The second bin's start plus this claimed size exceeds MaxInt32.
	abs := baseBlockSize + int(binStart)
	binary.LittleEndian.PutUint32(h.data[abs+8:abs+12], 0x7ffff000)

	assertRecoverableValue(t, h)
}

func writeRecoverableValue(t *testing.T, h *Hive, offset uint32) {
	t.Helper()
	const name = "Recovered"
	value := &KeyValue{
		Signature: vkSignature, NameLength: uint16(len(name)), Flags: ValueCompName,
		NameRaw: []byte(name), DataType: RegDword, DataSize: 0x80000004, DataOffset: 42,
	}
	record, err := value.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	h.setCellSize(offset, 64)
	h.writeCellContent(offset, record)
}

func assertRecoverableValue(t *testing.T, h *Hive) {
	t.Helper()
	values, err := h.RecoverDeletedValues()
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0].Name() != "Recovered" {
		t.Fatalf("recovered %d values, want the intact record", len(values))
	}
}
