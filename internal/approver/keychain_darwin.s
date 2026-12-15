//go:build darwin

#include "textflag.h"

// Security.framework の関数へ飛ぶだけの入口（x/sys/unix と同じ形）。

TEXT ikesu_approver_find_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_SecKeychainFindGenericPassword(SB)
GLOBL	·keychainFindAddr(SB), RODATA, $8
DATA	·keychainFindAddr(SB)/8, $ikesu_approver_find_trampoline<>(SB)

TEXT ikesu_approver_add_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_SecKeychainAddGenericPassword(SB)
GLOBL	·keychainAddAddr(SB), RODATA, $8
DATA	·keychainAddAddr(SB)/8, $ikesu_approver_add_trampoline<>(SB)

TEXT ikesu_approver_free_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_SecKeychainItemFreeContent(SB)
GLOBL	·keychainFreeAddr(SB), RODATA, $8
DATA	·keychainFreeAddr(SB)/8, $ikesu_approver_free_trampoline<>(SB)

TEXT ikesu_approver_delete_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_SecKeychainItemDelete(SB)
GLOBL	·keychainDeleteAddr(SB), RODATA, $8
DATA	·keychainDeleteAddr(SB)/8, $ikesu_approver_delete_trampoline<>(SB)

TEXT ikesu_approver_interaction_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_SecKeychainSetUserInteractionAllowed(SB)
GLOBL	·keychainInteractionAddr(SB), RODATA, $8
DATA	·keychainInteractionAddr(SB)/8, $ikesu_approver_interaction_trampoline<>(SB)

TEXT ikesu_approver_release_trampoline<>(SB),NOSPLIT,$0-0
	JMP	ikesu_approver_CFRelease(SB)
GLOBL	·cfReleaseAddr(SB), RODATA, $8
DATA	·cfReleaseAddr(SB)/8, $ikesu_approver_release_trampoline<>(SB)
