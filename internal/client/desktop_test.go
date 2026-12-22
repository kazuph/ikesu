package client

// The tests decide for themselves whether they run inside Ikesu.app
// (withDesktopApp); the variable of the shell running them must not leak in.
func init() { desktopApp = false }
