package approver

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// Dir は、このマシンの approver の状態のフォルダ（サーバーの api.StateDir()/guard-approver）。
// 中身:
//   - machine-id: このマシンの ID（署名の宛先・秘密鍵のアカウント）
//   - trusted.json: 信頼する approver の公開鍵（相手側）
//   - nonces.json: 使った使い捨ての値（期限まで）
//   - local.json: このマシンで作った approver の公開鍵（Mac 側。秘密鍵は鍵束）
//   - lock: 書き込みの排他
type Dir string

// TrustedKey は信頼する approver の鍵。
type TrustedKey struct {
	Key     string `json:"key"`
	Label   string `json:"label,omitempty"`
	AddedMS int64  `json:"added_unix_ms"`
}

// Local は、このマシンで作った approver の公開鍵の記録。
type Local struct {
	MachineID string `json:"machine_id"`
	PublicKey string `json:"public_key"`
}

func (d Dir) path(name string) string { return filepath.Join(string(d), name) }

// ensure はフォルダを 0700 で作り、他人が書けるフォルダ・自分のものでないフォルダは断る。
func (d Dir) ensure() error {
	if d == "" {
		return errors.New("approver state directory is not set")
	}
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(string(d))
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("approver state directory %s must be a private directory (0700)", d)
	}
	if st, ok := info.Sys().(*unix.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("approver state directory %s is not owned by this user", d)
	}
	return nil
}

// locked は排他の中で fn を走らせる。
func (d Dir) locked(fn func() error) error {
	if err := d.ensure(); err != nil {
		return err
	}
	f, err := os.OpenFile(d.path("lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return fn()
}

// readPrivate は 0600 で自分のファイルだけを読む（無ければ nil, nil）。
func (d Dir) readPrivate(name string) ([]byte, error) {
	f, err := os.OpenFile(d.path(name), os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a private file (0600)", d.path(name))
	}
	if st, ok := info.Sys().(*unix.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s is not owned by this user", d.path(name))
	}
	return os.ReadFile(d.path(name))
}

// writePrivate は一時ファイルから置き換えて 0600 で書く。
func (d Dir) writePrivate(name string, data []byte) error {
	tmp, err := os.CreateTemp(string(d), "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.path(name))
}

// MachineID は、このマシンの ID（無ければ作る）。
func (d Dir) MachineID() (string, error) {
	var id string
	err := d.locked(func() error {
		b, err := d.readPrivate("machine-id")
		if err != nil {
			return err
		}
		if b != nil {
			id = string(b)
			if raw, err := hex.DecodeString(id); err != nil || len(raw) != 16 {
				return fmt.Errorf("%s is corrupt", d.path("machine-id"))
			}
			return nil
		}
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		id = hex.EncodeToString(raw[:])
		return d.writePrivate("machine-id", []byte(id))
	})
	return id, err
}

func (d Dir) trustedLocked() ([]TrustedKey, error) {
	b, err := d.readPrivate("trusted.json")
	if err != nil || b == nil {
		return nil, err
	}
	var keys []TrustedKey
	if err := json.Unmarshal(b, &keys); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", d.path("trusted.json"), err)
	}
	return keys, nil
}

// Trusted は信頼する鍵の一覧。
func (d Dir) Trusted() ([]TrustedKey, error) {
	var keys []TrustedKey
	err := d.locked(func() (err error) {
		keys, err = d.trustedLocked()
		return err
	})
	return keys, err
}

// TrustedPublicKeys は信頼する鍵（読めない行があれば全体を誤りにする。fail closed）。
func (d Dir) TrustedPublicKeys() ([]ed25519.PublicKey, error) {
	keys, err := d.Trusted()
	if err != nil {
		return nil, err
	}
	out := make([]ed25519.PublicKey, 0, len(keys))
	for _, k := range keys {
		p, err := ParsePublicKey(k.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// Trust は鍵を信頼する鍵に加える（既にあれば何もしない。added は加えたか）。
func (d Dir) Trust(key ed25519.PublicKey, label string, now time.Time) (added bool, err error) {
	text := FormatPublicKey(key)
	err = d.locked(func() error {
		keys, err := d.trustedLocked()
		if err != nil {
			return err
		}
		if slices.ContainsFunc(keys, func(k TrustedKey) bool { return k.Key == text }) {
			return nil
		}
		keys = append(keys, TrustedKey{Key: text, Label: label, AddedMS: now.UnixMilli()})
		b, err := json.MarshalIndent(keys, "", "  ")
		if err != nil {
			return err
		}
		added = true
		return d.writePrivate("trusted.json", append(b, '\n'))
	})
	return added, err
}

// Remove は鍵を信頼する鍵から外す（removed は外したか）。
func (d Dir) Remove(key ed25519.PublicKey) (removed bool, err error) {
	text := FormatPublicKey(key)
	err = d.locked(func() error {
		keys, err := d.trustedLocked()
		if err != nil {
			return err
		}
		n := len(keys)
		keys = slices.DeleteFunc(keys, func(k TrustedKey) bool { return k.Key == text })
		if len(keys) == n {
			return nil
		}
		b, err := json.MarshalIndent(keys, "", "  ")
		if err != nil {
			return err
		}
		removed = true
		return d.writePrivate("trusted.json", append(b, '\n'))
	})
	return removed, err
}

// UseNonce は使い捨ての値 nonce を使ったと記録する。既に使っていれば ErrReplay。期限の過ぎた値は
// 消す。記録はファイルに残すので、サーバーを再起動しても同じ値は通らない。
func (d Dir) UseNonce(nonce string, expires, now time.Time) error {
	if nonce == "" {
		return ErrMalformed
	}
	return d.locked(func() error {
		b, err := d.readPrivate("nonces.json")
		if err != nil {
			return err
		}
		used := map[string]int64{}
		if b != nil {
			if err := json.Unmarshal(b, &used); err != nil {
				return fmt.Errorf("%s is corrupt: %w", d.path("nonces.json"), err)
			}
		}
		for n, exp := range used {
			if exp < now.UnixMilli() {
				delete(used, n)
			}
		}
		if _, seen := used[nonce]; seen {
			return ErrReplay
		}
		used[nonce] = expires.UnixMilli()
		out, err := json.Marshal(used)
		if err != nil {
			return err
		}
		return d.writePrivate("nonces.json", out)
	})
}

// Local は、このマシンで作った approver の記録（無ければ ErrKeyNotFound）。
func (d Dir) Local() (Local, error) {
	var l Local
	err := d.locked(func() error {
		b, err := d.readPrivate("local.json")
		if err != nil {
			return err
		}
		if b == nil {
			return ErrKeyNotFound
		}
		if err := json.Unmarshal(b, &l); err != nil || l.MachineID == "" {
			return fmt.Errorf("%s is corrupt", d.path("local.json"))
		}
		_, err = ParsePublicKey(l.PublicKey)
		return err
	})
	return l, err
}

// SetLocal は、このマシンで作った approver の記録を書く。
func (d Dir) SetLocal(l Local) error {
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return d.locked(func() error { return d.writePrivate("local.json", append(b, '\n')) })
}

// Init は、このマシンの approver の鍵の組を作る。秘密鍵は store（Mac では鍵束）だけに置き、公開鍵を
// local.json に書いて返す。既に鍵があれば、force のときだけ作り直す（古い鍵を信頼している相手では
// 新しい鍵を信頼し直す必要がある）。
func Init(d Dir, store KeyStore, force bool) (ed25519.PublicKey, error) {
	machine, err := d.MachineID()
	if err != nil {
		return nil, err
	}
	if _, err := store.Load(machine); err == nil {
		if !force {
			return nil, ErrKeyExists
		}
		if err := store.Delete(machine); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, ErrKeyNotFound) {
		return nil, err
	}
	seed, public, err := GenerateSeed()
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	if err := store.Save(machine, seed); err != nil {
		return nil, err
	}
	if err := d.SetLocal(Local{MachineID: machine, PublicKey: FormatPublicKey(public)}); err != nil {
		return nil, err
	}
	return public, nil
}

// LoadSigner は、このマシンの approver の秘密鍵（seed）を store から読み、local.json の公開鍵と
// 合うことを確かめる。
func LoadSigner(d Dir, store KeyStore) ([]byte, error) {
	l, err := d.Local()
	if err != nil {
		return nil, err
	}
	seed, err := store.Load(l.MachineID)
	if err != nil {
		return nil, err
	}
	public, err := PublicFromSeed(seed)
	if err != nil {
		clear(seed)
		return nil, err
	}
	if FormatPublicKey(public) != l.PublicKey {
		clear(seed)
		return nil, errors.New("approver key in the keychain does not match local.json; run `ikesu guard approver init --force` and trust the new key again")
	}
	return seed, nil
}
