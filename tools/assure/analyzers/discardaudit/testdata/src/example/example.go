package example

func result() (int, error) { return 0, nil }

var Count, _ = result() // want "discarded error result"
var _, Err = result()
var OtherCount, _ = 1, error(nil) // want "discarded error result"
var _, OtherErr = 1, error(nil)
