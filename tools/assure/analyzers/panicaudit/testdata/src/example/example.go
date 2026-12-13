package example

func bad() {
	panic("bad") // want "panic requires a PANIC:"
}
func good() {
	// PANIC: an invalid configuration makes the benchmark unusable.
	panic("invalid")
}
func inline() {
	panic("invalid") // PANIC: fail this benchmark.
}
func shadowed() {
	panic := func(s string) {}
	panic("not built-in")
}
