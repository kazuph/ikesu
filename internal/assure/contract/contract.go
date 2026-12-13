// Package contract checks preconditions, postconditions and invariants.
// Calls always check their arguments. Guard optional checks with On to remove
// argument evaluation from builds without the ikesu_contracts tag:
//
//	if contract.On {
//	    contract.Requires(inputIsValid(value), "invalid input")
//	}
package contract

// Requires panics if a precondition is false.
func Requires(ok bool, msg string) {
	if !ok {
		panic("contract: requires: " + msg) // PANIC: 前提違反の呼び出しを、その場で停止してテストで検出する。
	}
}

// Ensures panics if a postcondition is false.
func Ensures(ok bool, msg string) {
	if !ok {
		panic("contract: ensures: " + msg) // PANIC: 結果が事後条件を破った箇所で停止する。
	}
}

// Invariant panics if an invariant is false.
func Invariant(ok bool, msg string) {
	if !ok {
		panic("contract: invariant: " + msg) // PANIC: 不変条件を破った状態を後続処理に渡さない。
	}
}
