package server

import "math"

// roundFileAllocation reports the smallest number of whole allocation units
// that fits the allocated data, bounded by the signed wire field.
func roundFileAllocation(allocated int64) int64 {
	const unit = defaultBytesPerSector * defaultSectorsPerAllocationUnit
	if allocated > math.MaxInt64-unit+1 {
		return math.MaxInt64 / unit * unit
	}
	return (allocated + unit - 1) / unit * unit
}
