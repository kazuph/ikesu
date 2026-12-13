package checked

import (
	"math"
	"math/big"
	"strconv"
	"testing"
)

func TestAllInt8Pairs(t *testing.T)  { checkPairs[int8](t, -128, 127) }
func TestAllUint8Pairs(t *testing.T) { checkPairs[uint8](t, 0, 255) }

func checkPairs[T Integer](t *testing.T, min, max int64) {
	t.Helper()
	var left, right, want big.Int
	check := func(name string, a, b int64, got T, ok bool) {
		if fits := want.Int64() >= min && want.Int64() <= max; fits != ok || (ok && int64(got) != want.Int64()) {
			t.Fatalf("%s(%d, %d) = (%d, %t), exact result %s", name, a, b, got, ok, &want)
		}
	}
	for a := min; a <= max; a++ {
		left.SetInt64(a)
		for b := min; b <= max; b++ {
			right.SetInt64(b)
			want.Add(&left, &right)
			got, ok := Add(T(a), T(b))
			check("Add", a, b, got, ok)
			want.Sub(&left, &right)
			got, ok = Sub(T(a), T(b))
			check("Sub", a, b, got, ok)
			want.Mul(&left, &right)
			got, ok = Mul(T(a), T(b))
			check("Mul", a, b, got, ok)
		}
	}
}

func TestNarrowAll16BitValues(t *testing.T) {
	for i := int64(0); i <= math.MaxUint16; i++ {
		checkNarrowSet(t, uint16(i))
		checkNarrowSet(t, int16(i))
	}
}

func checkNarrowSet[T Integer](t *testing.T, v T) {
	t.Helper()
	checkNarrow[int8](t, v, math.MinInt8, math.MaxInt8)
	checkNarrow[uint8](t, v, 0, math.MaxUint8)
	checkNarrow[int16](t, v, math.MinInt16, math.MaxInt16)
	checkNarrow[uint16](t, v, 0, math.MaxUint16)
}

func checkNarrow[To, From Integer](t *testing.T, v From, min, max int64) {
	t.Helper()
	got, ok := Narrow[To](v)
	if want := int64(v); ok != (want >= min && want <= max) || (ok && int64(got) != want) {
		t.Fatalf("Narrow[%T](%d) = (%d, %t), destination range [%d, %d]", got, v, got, ok, min, max)
	}
}

func TestFullWidthAndNamedIntegers(t *testing.T) {
	type signed int64
	type unsigned uint64
	if _, ok := Mul(signed(math.MinInt64), -1); ok {
		t.Fatal("minimum signed integer times -1 overflowed")
	}
	if got, ok := Mul(signed(-1), math.MinInt64+1); !ok || got != math.MaxInt64 {
		t.Fatalf("product = (%d, %t)", got, ok)
	}
	if _, ok := Mul(unsigned(math.MaxUint64), 2); ok {
		t.Fatal("maximum unsigned integer times 2 overflowed")
	}
	if _, ok := Narrow[unsigned](signed(-1)); ok {
		t.Fatal("converted a negative value to unsigned")
	}
	if _, ok := Narrow[signed](unsigned(math.MaxUint64)); ok {
		t.Fatal("converted an out-of-range unsigned value to signed")
	}
	if got, ok := Narrow[unsigned](unsigned(math.MaxUint64)); !ok || got != math.MaxUint64 {
		t.Fatalf("conversion = (%d, %t)", got, ok)
	}
}

func TestFloatToInt(t *testing.T) {
	limit := math.Ldexp(1, strconv.IntSize-1)
	inside := math.Nextafter(limit, 0)
	if strconv.IntSize == 32 {
		inside = math.MaxInt32
	}
	for _, tc := range []struct {
		value float64
		want  int
		ok    bool
	}{
		{math.NaN(), 0, false}, {math.Inf(1), 0, false}, {math.Inf(-1), 0, false},
		{0.5, 0, true}, {-0.5, 0, true},
		{inside, int(inside), true},
		{limit, 0, false}, {math.Nextafter(limit, math.Inf(1)), 0, false},
		{-limit, math.MinInt, true},
		{math.Nextafter(-limit, 0), int(math.Nextafter(-limit, 0)), true},
		{math.Nextafter(-limit, math.Inf(-1)), 0, false},
		{math.Ldexp(1, 63), 0, false},
	} {
		got, ok := FloatToInt(tc.value)
		if got != tc.want || ok != tc.ok {
			t.Errorf("FloatToInt(%g) = (%d, %t), want (%d, %t)", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}
