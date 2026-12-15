//go:build !darwin

package approver

import "errors"

// PlatformKeyStore は、この OS で秘密鍵を置く場所。ブリッジは Mac だけで動くので、Mac 以外では
// 鍵を作らない（秘密鍵を平文のファイルに置かないため）。
func PlatformKeyStore() (KeyStore, error) {
	return nil, errors.New("guard approver keys are only supported on macOS (the bridges run on the Mac)")
}
