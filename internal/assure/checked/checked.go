// Package checked performs integer arithmetic and conversions with range checks.
package checked

import (
	"math"
	"strconv"
)

// Integer includes signed and unsigned integers and types based on them.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

// Add returns the sum, or zero and false if the sum is out of range.
func Add[T Integer](a, b T) (T, bool) {
	sum := a + b
	if (b > 0 && sum < a) || (b < 0 && sum > a) {
		return 0, false
	}
	return sum, true
}

// Sub returns the difference, or zero and false if it is out of range.
func Sub[T Integer](a, b T) (T, bool) {
	difference := a - b
	if (b > 0 && difference > a) || (b < 0 && difference < a) {
		return 0, false
	}
	return difference, true
}

// Mul returns the product, or zero and false if it is out of range.
func Mul[T Integer](a, b T) (T, bool) {
	product := a * b
	if a == 0 || b == 0 {
		return 0, true
	}
	// The sign also detects MinInt * -1, where Go's division can wrap too.
	if (product < 0) != ((a < 0) != (b < 0)) || product/a != b {
		return 0, false
	}
	return product, true
}

// Narrow returns v as To, or zero and false if To cannot represent v.
func Narrow[To, From Integer](v From) (To, bool) {
	converted := To(v)
	if (v < 0) != (converted < 0) || From(converted) != v {
		return 0, false
	}
	return converted, true
}

// FloatToInt truncates a finite value in the int range toward zero.
// It returns zero and false for NaN, infinity, and values outside that range.
func FloatToInt(f float64) (int, bool) {
	const minInt = -1 << (strconv.IntSize - 1)
	const maxInt = -minInt - 1
	// On 64-bit targets float64(maxInt) rounds up to -minInt.
	if math.IsNaN(f) || f < minInt || f > maxInt || f >= -minInt {
		return 0, false
	}
	return int(f), true
}
