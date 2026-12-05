package server

import (
	"bytes"
	"testing"
)

func TestReadAndXHandlesSentinelAndUnsignedHighCount(t *testing.T) {
	const fileSize = 200 * 1024
	client, fid := openLargeFile(t, conformanceConfig(SigningDisabled), fileSize)
	content := countingBytes(fileSize)

	for _, tc := range []struct {
		name     string
		low      uint16
		extended uint32
		want     int
	}{
		{"sentinel", 0x0100, 0xFFFFFFFF, 0x0100},
		{"sentinel with zero reserved", 0x0100, 0x0000FFFF, 0x0100},
		{"sentinel with zero low count", 0, 0xBEEFFFFF, 0},
		{"unsigned high bit", 0x0100, 0xBEEF8000, DefaultMaxLargeTransfer},
		{"largest non-sentinel high", 0xFFFF, 0x0000FFFE, DefaultMaxLargeTransfer},
		{"ordinary large count", 0x8000, 0xFFFF0001, DefaultMaxLargeTransfer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := sendReadAndx(t, client, fid, tc.low, tc.extended)
			response := readReplyOf(t, raw)
			if got := int(response.DataLengthHigh)<<16 | int(response.DataLength); got != tc.want {
				t.Fatalf("READ_ANDX returned %d bytes, want %d", got, tc.want)
			}
			if tc.want > 0 {
				start := int(response.DataOffset)
				end := start + tc.want
				if end > len(raw) || !bytes.Equal(raw[start:end], content[:tc.want]) {
					t.Error("READ_ANDX payload does not match the file bytes")
				}
			}
		})
	}
}
