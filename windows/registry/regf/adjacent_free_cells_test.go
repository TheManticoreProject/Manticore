package regf

import (
	"bytes"
	"testing"
)

func TestSetValueReusesAdjacentFreeCells(t *testing.T) {
	h, start := hiveWithCellSpace(t)
	const freeSize = 512
	h.setCellSize(start, freeSize)
	h.setCellSize(start+freeSize, freeSize)
	padBinWithAllocatedCell(h, start+2*freeSize)

	assertValueAllocatedAt(t, h, start, h.BaseBlock().HiveBinsDataSize)
}

func TestSetValuePrefersFittingSingleFreeCell(t *testing.T) {
	h, start := hiveWithCellSpace(t)
	const freeSize = 512
	h.setCellSize(start, freeSize)
	h.setCellSize(start+freeSize, freeSize)
	h.setCellSize(start+2*freeSize, 1024)
	padBinWithAllocatedCell(h, start+2*freeSize+1024)

	assertValueAllocatedAt(t, h, start+2*freeSize, h.BaseBlock().HiveBinsDataSize)
}

func TestSetValueDoesNotCombineSeparatedFreeCells(t *testing.T) {
	h, start := hiveWithCellSpace(t)
	const freeSize, allocatedSize = 512, 16
	h.setCellSize(start, freeSize)
	h.setCellSize(start+freeSize, -allocatedSize)
	h.setCellSize(start+freeSize+allocatedSize, freeSize)
	padBinWithAllocatedCell(h, start+2*freeSize+allocatedSize)
	binsSize := h.BaseBlock().HiveBinsDataSize

	assertValueAllocatedAt(t, h, binsSize+hbinHeaderSize, binsSize+txlogPageSize)
}

func TestSetValueDoesNotCombineFreeCellsAcrossHiveBins(t *testing.T) {
	h, start := hiveWithCellSpace(t)
	const freeSize = 512
	firstBinSize := h.BaseBlock().HiveBinsDataSize
	h.setCellSize(start, -int32(firstBinSize-start-freeSize))
	h.setCellSize(firstBinSize-freeSize, freeSize)

	secondBinCell, err := h.growForCell(freeSize)
	if err != nil {
		t.Fatal(err)
	}
	h.setCellSize(secondBinCell, freeSize)
	padBinWithAllocatedCell(h, secondBinCell+freeSize)
	binsSize := h.BaseBlock().HiveBinsDataSize

	assertValueAllocatedAt(t, h, binsSize+hbinHeaderSize, binsSize+txlogPageSize)
}

func hiveWithCellSpace(t *testing.T) (*Hive, uint32) {
	t.Helper()
	h := openWritable(t)
	var start uint32
	h.walkCells(func(offset uint32, _ bool, content []byte) bool {
		start = offset + 4 + uint32(len(content))
		return true
	})
	return h, start
}

func padBinWithAllocatedCell(h *Hive, offset uint32) {
	h.setCellSize(offset, -int32(h.BaseBlock().HiveBinsDataSize-offset))
}

func assertValueAllocatedAt(t *testing.T, h *Hive, wantDataOffset, wantBinsSize uint32) {
	t.Helper()
	payload := bytes.Repeat([]byte{0x49, 0x6d, 0x1e, 0xef}, 200)
	if err := h.SetValue("", "Large", RegBinary, payload); err != nil {
		t.Fatal(err)
	}
	raw, err := h.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(raw), baseBlockSize+int(wantBinsSize); got != want {
		t.Errorf("serialized hive occupies %d bytes, want %d", got, want)
	}
	reopened, err := OpenBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.BaseBlock().HiveBinsDataSize; got != wantBinsSize {
		t.Errorf("hive bins occupy %d bytes, want %d", got, wantBinsSize)
	}
	root, err := reopened.RootKey()
	if err != nil {
		t.Fatal(err)
	}
	values, err := root.Values()
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 2 || values[1].Name() != "Large" {
		t.Fatal("new value is missing after reopening")
	}
	if got := values[1].DataOffset; got != wantDataOffset {
		t.Errorf("new value data offset = %#x, want %#x", got, wantDataOffset)
	}
	if typ, got := mustGet(t, reopened, "", "Large"); typ != RegBinary || !bytes.Equal(got, payload) {
		t.Fatal("allocated value changed after reopening")
	}
	if typ, got := mustGet(t, reopened, "", "Val"); typ != RegDword || !bytes.Equal(got, le32(0x11111111)) {
		t.Fatal("the preexisting value changed after reopening")
	}
}
