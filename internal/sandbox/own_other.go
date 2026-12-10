//go:build !linux && !darwin

package sandbox

func ownDir(string) (string, bool) { return "", false }
