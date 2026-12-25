//go:build darwin

#include "textflag.h"

// The libSystem entry points stat_darwin.go calls, written like the
// trampolines of golang.org/x/sys/unix.

TEXT ikesu_host_self_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_machinestat_mach_host_self(SB)
GLOBL	·machHostSelfAddr(SB), RODATA, $8
DATA	·machHostSelfAddr(SB)/8, $ikesu_host_self_trampoline<>(SB)

TEXT ikesu_host_statistics64_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_machinestat_host_statistics64(SB)
GLOBL	·hostStatistics64Addr(SB), RODATA, $8
DATA	·hostStatistics64Addr(SB)/8, $ikesu_host_statistics64_trampoline<>(SB)
