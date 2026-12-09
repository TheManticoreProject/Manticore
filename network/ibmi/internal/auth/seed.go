package auth

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// SeedLength is the size of a client or server seed.
const SeedLength = 8

// maxSeed is the largest seed the host servers accept; zero is also invalid.
const maxSeed = 0xDFFFFFFFFFFFFFFF

// maxSeedDraws bounds rejection sampling. Each draw is accepted with
// probability 7/8, so failing 64 times means the source is broken.
const maxSeedDraws = 64

// ErrSeedSource is returned when the random source cannot produce a seed.
var ErrSeedSource = errors.New("auth: cannot generate a client seed")

// lastTimeSeed is the last millisecond value handed out by the clock
// source, so two seeds requested within the same millisecond still differ.
var lastTimeSeed atomic.Int64

// NewSeed returns the client seed. With a nil r it encodes the current UTC
// time in milliseconds, as JTOpen's System.currentTimeMillis() fills it
// (issue #2112); with an explicit reader it draws uniformly from
// [1, 0xDFFFFFFFFFFFFFFF] by rejection sampling.
func NewSeed(r io.Reader) ([SeedLength]byte, error) {
	if r == nil {
		var seed [SeedLength]byte
		binary.BigEndian.PutUint64(seed[:], timeSeed())
		return seed, nil
	}
	var seed [SeedLength]byte
	for i := 0; i < maxSeedDraws; i++ {
		if _, err := io.ReadFull(r, seed[:]); err != nil {
			return [SeedLength]byte{}, fmt.Errorf("%w: %w", ErrSeedSource, err)
		}
		if ValidSeed(seed) {
			return seed, nil
		}
	}
	return [SeedLength]byte{}, fmt.Errorf("%w: no value in range after %d draws", ErrSeedSource, maxSeedDraws)
}

// timeSeed returns the current UTC time in milliseconds, advanced past any
// value already handed out so rapid back-to-back calls still differ.
func timeSeed() uint64 {
	ms := time.Now().UnixMilli()
	for {
		prev := lastTimeSeed.Load()
		if ms <= prev {
			ms = prev + 1
		}
		if lastTimeSeed.CompareAndSwap(prev, ms) {
			return uint64(ms)
		}
	}
}

// ValidSeed reports whether seed is in the range the host servers accept.
func ValidSeed(seed [SeedLength]byte) bool {
	v := binary.BigEndian.Uint64(seed[:])
	return v != 0 && v <= maxSeed
}
