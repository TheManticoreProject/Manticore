package ese

import (
	"errors"
	"io"
	"testing"
)

func TestRowsRejectsTruncatedDataPage(t *testing.T) {
	image := buildSampleEDB()
	const dataPageOffset = 6 * edbPageSize
	for _, keep := range []int{0, edbPageSize - 1} {
		db, err := OpenBytes(image[:dataPageOffset+keep])
		if err != nil {
			t.Fatal(err)
		}
		tbl, err := db.Table("datatable")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tbl.Rows(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Rows with %d data-page bytes: got %v, want unexpected EOF", keep, err)
		}
	}
}
