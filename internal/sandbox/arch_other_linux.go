//go:build linux && !amd64 && !arm64

package sandbox

// auditArch が 0 の CPU では seccomp の決まりをかけない（通信を止める箱は作らない）。
const auditArch = 0
