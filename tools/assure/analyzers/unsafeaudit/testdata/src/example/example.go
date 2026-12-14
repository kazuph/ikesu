package example

import (
	_ "unsafe"
	u "unsafe"
)

// want +2 "go:linkname requires a SAFETY:"
//
//go:linkname alias example.target
func alias()

// SAFETY: the target keeps this exact signature.
//
//go:linkname justified example.target
func justified()

// want +2 "cgo directive requires a SAFETY:"
//
//go:cgo_import_dynamic example_puts puts "libc.so"

// SAFETY: resolved by the dynamic linker; called only through a trampoline.
//
//go:cgo_import_dynamic example_puts2 puts "libc.so"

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
