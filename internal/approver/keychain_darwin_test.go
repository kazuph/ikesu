//go:build darwin

package approver

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// 使い捨ての名前の項目を、ログインの鍵束に作って読み、消す。鍵束が使えない（ロック中・ssh の中）
// ときは飛ばす。確認の窓は出さない（SecKeychainSetUserInteractionAllowed で断る）。
func TestKeychainStoreRoundTrip(t *testing.T) {
	k := KeychainStore{Service: fmt.Sprintf("ikesu-guard-approver-test-%d-%d", os.Getpid(), time.Now().UnixNano())}
	const account = "test-machine"
	secret := []byte("0123456789abcdef0123456789abcdef")
	if err := k.Save(account, secret); err != nil {
		t.Skipf("keychain unavailable: %v", err)
	}
	t.Cleanup(func() { _ = k.Delete(account) })
	if err := k.Save(account, secret); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second save = %v, want ErrKeyExists", err)
	}
	got, err := k.Load(account)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("load = %q, %v", got, err)
	}
	if err := k.Delete(account); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Load(account); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("load after delete = %v, want ErrKeyNotFound", err)
	}
	if err := k.Delete(account); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("delete after delete = %v, want ErrKeyNotFound", err)
	}
}
