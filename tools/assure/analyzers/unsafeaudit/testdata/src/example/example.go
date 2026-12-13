package example

import (
	_ "unsafe"
	u "unsafe"
)

// want +2 "go:linkname directive"
//
//go:linkname alias example.target
func alias()

var x int
var _ = u.Pointer(&x) // want "unsafe.Pointer requires a SAFETY:"
var _ = u.Sizeof(x)   // SAFETY: only measures storage size.

// Size is fixed by the compiler.
// SAFETY: no pointer is dereferenced.
var _ = u.Alignof(x)

// SAFETY: blank line below breaks adjacency.

var _ = u.StringData("abc") // want "unsafe.StringData requires a SAFETY:"

func shadow() {
	u := struct{ Sizeof int }{}
	_ = u.Sizeof
}
