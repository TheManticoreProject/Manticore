package utils

import (
	crand "crypto/rand"
	"math/big"
	mrand "math/rand"
	randv2 "math/rand/v2"
)

// RandomString generates a random string of the specified length.
//
// Parameters:
// - length: The length of the random string to generate.
//
// Returns:
// - A string of the specified length.
func RandomString(length int) string {
	if length <= 0 {
		return ""
	}
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	b := make([]byte, length)
	rangeSize := big.NewInt(int64(len(charset)))
	for i := 0; i < length; i++ {
		n, err := crand.Int(crand.Reader, rangeSize)
		if err != nil {
			b[i] = charset[mrand.Intn(len(charset))]
			continue
		}
		b[i] = charset[n.Int64()]
	}

	return string(b)
}

// RandomInt generates a random integer between min (inclusive) and max (inclusive).
//
// Parameters:
// - min: The minimum value (inclusive).
// - max: The maximum value (inclusive).
//
// Returns:
// - A random integer within the specified range.
func RandomInt(min, max int) int {
	if min > max {
		min, max = max, min // Swap if min is greater than max
	}
	// The inclusive range can be as wide as 2^64 on a 64-bit platform.
	lower := big.NewInt(int64(min))
	width := new(big.Int).Sub(big.NewInt(int64(max)), lower)
	width.Add(width, big.NewInt(1))

	offset, err := crand.Int(crand.Reader, width)
	if err != nil {
		if width.IsUint64() {
			offset = new(big.Int).SetUint64(randv2.Uint64N(width.Uint64()))
		} else {
			offset = new(big.Int).SetUint64(randv2.Uint64())
		}
	}
	return int(offset.Add(offset, lower).Int64())
}

// RandomBytes generates a random byte slice of the specified length.
//
// Parameters:
// - length: The length of the byte slice to generate.
//
// Returns:
// - A byte slice filled with random data.
func RandomBytes(length int) []byte {
	if length <= 0 {
		return []byte{}
	}
	b := make([]byte, length)
	if _, err := crand.Read(b); err != nil {
		// Fallback to non-crypto PRNG if crypto/rand fails
		for i := range b {
			b[i] = byte(mrand.Intn(256))
		}
	}
	return b
}

// RandomBool generates a random boolean value.
//
// Returns:
// - A random boolean (true or false).
func RandomBool() bool {
	var one [1]byte
	if _, err := crand.Read(one[:]); err == nil {
		return (one[0] & 1) == 0 // 50% chance for true, 50% for false
	}
	return mrand.Intn(2) == 0
}
