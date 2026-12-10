//go:build !linux && !darwin

package sandbox

// Exec は、箱を作れない OS では失敗する。
func Exec(p Policy, argv []string, env []string) error {
	return ErrUnsupported
}
