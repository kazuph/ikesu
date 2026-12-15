//go:build darwin

package approver

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// Security.framework の鍵束（Keychain）を cgo なしで呼ぶ（配布物は CGO_ENABLED=0 で作るため）。
// 呼び方は golang.org/x/sys/unix と同じ: 動的に読む関数を cgo_import_dynamic で宣言し、
// keychain_darwin.s の入口へ syscall.syscall9 で飛ぶ（runtime が C の呼び出し規約へ直す）。
//
// 鍵束の項目は、このプロセス（ikesu の実行ファイル）が作る。作ったアプリだけが確認なしに読める
// 既定の ACL になり、`security find-generic-password -w` など他のプログラムからの読み出しは
// macOS の確認の窓を出す。ここでは確認の窓を出させない（SecKeychainSetUserInteractionAllowed
// で断る）ので、窓が要る読み出しは失敗する（fail closed）。

// SAFETY: the dynamic linker resolves these Security.framework and CoreFoundation
// symbols at load time (as golang.org/x/sys/unix does for libc); they are called
// only through the trampolines in keychain_darwin.s with the documented
// signatures, and no Go pointer is retained by the callee after it returns.
//go:cgo_import_dynamic ikesu_approver_SecKeychainFindGenericPassword SecKeychainFindGenericPassword "/System/Library/Frameworks/Security.framework/Versions/A/Security"
//go:cgo_import_dynamic ikesu_approver_SecKeychainAddGenericPassword SecKeychainAddGenericPassword "/System/Library/Frameworks/Security.framework/Versions/A/Security"
//go:cgo_import_dynamic ikesu_approver_SecKeychainItemFreeContent SecKeychainItemFreeContent "/System/Library/Frameworks/Security.framework/Versions/A/Security"
//go:cgo_import_dynamic ikesu_approver_SecKeychainItemDelete SecKeychainItemDelete "/System/Library/Frameworks/Security.framework/Versions/A/Security"
//go:cgo_import_dynamic ikesu_approver_SecKeychainSetUserInteractionAllowed SecKeychainSetUserInteractionAllowed "/System/Library/Frameworks/Security.framework/Versions/A/Security"
//go:cgo_import_dynamic ikesu_approver_CFRelease CFRelease "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation"

// keychain_darwin.s が入口の番地を入れる。
var keychainFindAddr, keychainAddAddr, keychainFreeAddr, keychainDeleteAddr, keychainInteractionAddr, cfReleaseAddr uintptr

// SAFETY: syscall.syscall9 は x/sys/unix も linkname で使う、runtime の libc 呼び出し（C の
// 呼び出し規約へ直し、システムスタックで呼ぶ）。本体の無い宣言なので、引数の
// uintptr(unsafe.Pointer(..)) は呼び出しの間生きている。
//
//go:linkname syscall_syscall9 syscall.syscall9
func syscall_syscall9(fn, a1, a2, a3, a4, a5, a6, a7, a8, a9 uintptr) (r1, r2 uintptr, err syscall.Errno)

const (
	errSecDuplicateItem         = -25299
	errSecItemNotFound          = -25300
	errSecInteractionNotAllowed = -25308
)

// keychainMu は、確認の窓を断る設定（プロセス全体のもの）と呼び出しを順にする。
var keychainMu sync.Mutex

func osStatus(r1 uintptr) int32 { return int32(uint32(r1)) }

// keychainCall は、ポインターを渡さない呼び出し（値だけの引数）に使う。ポインターを渡す呼び出しは、
// 変換（uintptr(unsafe.Pointer(..))）を syscall_syscall9 の引数の中に直接書く（本体の無い関数への
// 引数の変換だけが、呼び出しの間ポインターの先を生かし、動かさないため）。
func keychainCall(fn, a1, a2 uintptr) int32 {
	r1, _, _ := syscall_syscall9(fn, a1, a2, 0, 0, 0, 0, 0, 0, 0)
	return osStatus(r1)
}

func keychainError(call string, status int32) error {
	switch status {
	case 0:
		return nil
	case errSecItemNotFound:
		return ErrKeyNotFound
	case errSecDuplicateItem:
		return ErrKeyExists
	case errSecInteractionNotAllowed:
		return fmt.Errorf("%s: the keychain needs user interaction (locked, or another program's item); refusing to prompt", call)
	}
	return fmt.Errorf("%s: keychain error %d", call, status)
}

func noInteraction() {
	keychainCall(keychainInteractionAddr, 0, 0)
}

// KeychainStore は macOS の鍵束（generic password）に秘密鍵を置く。
type KeychainStore struct {
	// Service は項目のサービス名（本番は KeychainService）。
	Service string
}

func (k KeychainStore) service() string {
	if k.Service == "" {
		return KeychainService
	}
	return k.Service
}

// Save は新しい項目を作る。同じ項目が既にあれば ErrKeyExists。
func (k KeychainStore) Save(account string, secret []byte) error {
	if account == "" || len(secret) == 0 {
		return errors.New("keychain: account and secret are required")
	}
	svc, acct := []byte(k.service()), []byte(account)
	data := append([]byte(nil), secret...)
	keychainMu.Lock()
	defer keychainMu.Unlock()
	noInteraction()
	r1, _, _ := syscall_syscall9(keychainAddAddr, 0,
		uintptr(len(svc)), uintptr(unsafe.Pointer(&svc[0])), // SAFETY: 空でない配列の先頭と長さを同期呼び出しへ渡す。
		uintptr(len(acct)), uintptr(unsafe.Pointer(&acct[0])), // SAFETY: 同上。
		uintptr(len(data)), uintptr(unsafe.Pointer(&data[0])), // SAFETY: 同上。鍵束が中身を写す。
		0, 0)
	status := osStatus(r1)
	runtime.KeepAlive(svc)
	runtime.KeepAlive(acct)
	clear(data)
	runtime.KeepAlive(data)
	return keychainError("SecKeychainAddGenericPassword", status)
}

// Load は項目の中身を返す。無ければ ErrKeyNotFound。
func (k KeychainStore) Load(account string) ([]byte, error) {
	if account == "" {
		return nil, errors.New("keychain: account is required")
	}
	svc, acct := []byte(k.service()), []byte(account)
	length := new(uint32)
	data := new(unsafe.Pointer) // SAFETY: 鍵束が返す C の領域の番地を受ける出力先（Go のヒープの外を指す）。
	keychainMu.Lock()
	defer keychainMu.Unlock()
	noInteraction()
	r1, _, _ := syscall_syscall9(keychainFindAddr, 0,
		uintptr(len(svc)), uintptr(unsafe.Pointer(&svc[0])), // SAFETY: 空でない配列の先頭と長さを同期呼び出しへ渡す。
		uintptr(len(acct)), uintptr(unsafe.Pointer(&acct[0])), // SAFETY: 同上。
		uintptr(unsafe.Pointer(length)), uintptr(unsafe.Pointer(data)), // SAFETY: 出力先。鍵束が長さと中身の番地を書く。
		0, 0)
	status := osStatus(r1)
	runtime.KeepAlive(svc)
	runtime.KeepAlive(acct)
	if err := keychainError("SecKeychainFindGenericPassword", status); err != nil {
		return nil, err
	}
	if *data == nil {
		return nil, errors.New("SecKeychainFindGenericPassword: no data")
	}
	out := make([]byte, *length)
	// SAFETY: 鍵束が返した、長さ *length の読み取り専用の領域（SecKeychainItemFreeContent で返すまで有効）を写す。
	copy(out, unsafe.Slice((*byte)(*data), *length))
	keychainCall(keychainFreeAddr, 0, uintptr(*data))
	runtime.KeepAlive(length)
	runtime.KeepAlive(data)
	return out, nil
}

// Delete は項目を消す。無ければ ErrKeyNotFound。
func (k KeychainStore) Delete(account string) error {
	if account == "" {
		return errors.New("keychain: account is required")
	}
	svc, acct := []byte(k.service()), []byte(account)
	item := new(uintptr)
	keychainMu.Lock()
	defer keychainMu.Unlock()
	noInteraction()
	// 中身は読まない（長さと中身の出力先を 0 にする）。項目の参照だけを得る。
	r1, _, _ := syscall_syscall9(keychainFindAddr, 0,
		uintptr(len(svc)), uintptr(unsafe.Pointer(&svc[0])), // SAFETY: 空でない配列の先頭と長さを同期呼び出しへ渡す。
		uintptr(len(acct)), uintptr(unsafe.Pointer(&acct[0])), // SAFETY: 同上。
		0, 0, uintptr(unsafe.Pointer(item)), 0) // SAFETY: 出力先。鍵束が項目の参照を書く。
	status := osStatus(r1)
	runtime.KeepAlive(svc)
	runtime.KeepAlive(acct)
	if err := keychainError("SecKeychainFindGenericPassword", status); err != nil {
		return err
	}
	ref := *item
	runtime.KeepAlive(item)
	if ref == 0 {
		return errors.New("SecKeychainFindGenericPassword: no item")
	}
	status = keychainCall(keychainDeleteAddr, ref, 0)
	keychainCall(cfReleaseAddr, ref, 0)
	return keychainError("SecKeychainItemDelete", status)
}

// PlatformKeyStore は、この OS で秘密鍵を置く場所。
func PlatformKeyStore() (KeyStore, error) { return KeychainStore{}, nil }
