//go:build !darwin

package server

// Ikesu.app は Mac だけにある。
func verifyDesktopApp(int) bool { return false }
