package approver

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testClaim(t *testing.T, now time.Time) Claim {
	t.Helper()
	nonce, err := NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	return Claim{Machine: "m-remote", Decision: "dec-1", Option: "approve", IssuedAt: now.UnixMilli(), Nonce: nonce}
}

func newSeed(t *testing.T) ([]byte, ed25519.PublicKey) {
	t.Helper()
	seed, public, err := GenerateSeed()
	if err != nil {
		t.Fatal(err)
	}
	return seed, public
}

func TestSignVerify(t *testing.T) {
	t.Parallel()
	now := time.Now()
	seed, public := newSeed(t)
	c := testClaim(t, now)
	c.Text = "ok"
	blob, err := Sign(seed, c)
	if err != nil {
		t.Fatal(err)
	}
	got, key, err := Verify(blob, []ed25519.PublicKey{public}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !key.Equal(public) || got.Decision != "dec-1" || got.Option != "approve" || got.Text != "ok" || got.Version != 1 {
		t.Fatalf("verified claim = %+v", got)
	}
	if err := CheckTarget(got, "m-remote", "dec-1", "approve", "ok"); err != nil {
		t.Fatal(err)
	}
	inspected, err := Inspect(blob)
	if err != nil || inspected != got {
		t.Fatalf("inspect = %+v, %v", inspected, err)
	}
}

func TestVerifyRejectsUntrustedKey(t *testing.T) {
	t.Parallel()
	now := time.Now()
	seed, _ := newSeed(t)
	_, other := newSeed(t)
	blob, err := Sign(seed, testClaim(t, now))
	if err != nil {
		t.Fatal(err)
	}
	for _, trusted := range [][]ed25519.PublicKey{nil, {other}} {
		if _, _, err := Verify(blob, trusted, now); !errors.Is(err, ErrUntrusted) {
			t.Fatalf("untrusted key verified: %v", err)
		}
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	t.Parallel()
	now := time.Now()
	seed, public := newSeed(t)
	blob, err := Sign(seed, testClaim(t, now))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(blob)
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	// 選択肢を書き換えて、元の署名のまま送る。
	e.Claim = []byte(strings.Replace(string(e.Claim), `"approve"`, `"day_allow"`, 1))
	forged, _ := json.Marshal(e)
	if _, _, err := Verify(base64.RawURLEncoding.EncodeToString(forged), []ed25519.PublicKey{public}, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("tampered claim verified: %v", err)
	}
	// 信頼する鍵に入れ替えても、別の鍵の署名は通らない。
	otherSeed, otherPublic := newSeed(t)
	_ = otherSeed
	e2 := envelope{Claim: e.Claim, Key: otherPublic, Sig: e.Sig}
	swapped, _ := json.Marshal(e2)
	if _, _, err := Verify(base64.RawURLEncoding.EncodeToString(swapped), []ed25519.PublicKey{public, otherPublic}, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("swapped key verified: %v", err)
	}
	for _, bad := range []string{"", "!!", strings.Repeat("A", maxBlob+1), base64.RawURLEncoding.EncodeToString([]byte(`{"claim":"","key":"","sig":"","x":1}`))} {
		if _, _, err := Verify(bad, []ed25519.PublicKey{public}, now); !errors.Is(err, ErrMalformed) {
			t.Fatalf("malformed blob %q: %v", bad, err)
		}
	}
}

func TestVerifyExpiry(t *testing.T) {
	t.Parallel()
	now := time.Now()
	seed, public := newSeed(t)
	for _, tc := range []struct {
		issued time.Time
		ok     bool
	}{
		{now, true},
		{now.Add(-MaxAge + time.Second), true},
		{now.Add(-MaxAge - time.Second), false},
		{now.Add(MaxSkew - time.Second), true},
		{now.Add(MaxSkew + time.Second), false},
	} {
		c := testClaim(t, tc.issued)
		blob, err := Sign(seed, c)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = Verify(blob, []ed25519.PublicKey{public}, now)
		if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrExpired) {
			t.Fatalf("issued %v ago: err = %v, want ok=%v", now.Sub(tc.issued), err, tc.ok)
		}
	}
}

func TestCheckTargetMismatch(t *testing.T) {
	t.Parallel()
	c := testClaim(t, time.Now())
	for name, args := range map[string][4]string{
		"wrong machine":  {"m-other", "dec-1", "approve", ""},
		"empty machine":  {"", "dec-1", "approve", ""},
		"wrong decision": {"m-remote", "dec-2", "approve", ""},
		"wrong option":   {"m-remote", "dec-1", "reject", ""},
		"wrong text":     {"m-remote", "dec-1", "approve", "added"},
	} {
		if err := CheckTarget(c, args[0], args[1], args[2], args[3]); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestNonceReplayPersists(t *testing.T) {
	t.Parallel()
	d := Dir(filepath.Join(t.TempDir(), "approver"))
	now := time.Now()
	exp := now.Add(MaxAge + MaxSkew)
	if err := d.UseNonce("n1", exp, now); err != nil {
		t.Fatal(err)
	}
	// 別のプロセス（再起動後のサーバー）が同じフォルダを読んでも、同じ値は通らない。
	if err := Dir(string(d)).UseNonce("n1", exp, now); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed nonce = %v", err)
	}
	if err := d.UseNonce("n2", exp, now); err != nil {
		t.Fatal(err)
	}
	// 期限の過ぎた値は消える（その頃には Verify が時刻で断る）。
	later := exp.Add(time.Second)
	if err := d.UseNonce("n3", later.Add(MaxAge), later); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(string(d), "nonces.json"))
	if err != nil || strings.Contains(string(b), "n1") || !strings.Contains(string(b), "n3") {
		t.Fatalf("expired nonces kept: %s %v", b, err)
	}
	info, err := os.Stat(filepath.Join(string(d), "nonces.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("nonces.json mode = %v %v", info.Mode(), err)
	}
}

func TestTrustListRemove(t *testing.T) {
	t.Parallel()
	d := Dir(filepath.Join(t.TempDir(), "approver"))
	_, public := newSeed(t)
	now := time.Now()
	if added, err := d.Trust(public, "mac", now); err != nil || !added {
		t.Fatalf("trust = %v %v", added, err)
	}
	if added, err := d.Trust(public, "mac", now); err != nil || added {
		t.Fatalf("second trust = %v %v", added, err)
	}
	keys, err := d.TrustedPublicKeys()
	if err != nil || len(keys) != 1 || !keys[0].Equal(public) {
		t.Fatalf("trusted = %v %v", keys, err)
	}
	info, err := os.Stat(filepath.Join(string(d), "trusted.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("trusted.json mode = %v %v", info.Mode(), err)
	}
	if removed, err := d.Remove(public); err != nil || !removed {
		t.Fatalf("remove = %v %v", removed, err)
	}
	if keys, err := d.TrustedPublicKeys(); err != nil || len(keys) != 0 {
		t.Fatalf("trusted after remove = %v %v", keys, err)
	}
	// 他人が読めるファイルは読まない（fail closed）。
	if err := os.Chmod(filepath.Join(string(d), "trusted.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TrustedPublicKeys(); err == nil {
		t.Fatal("world-readable trusted.json was accepted")
	}
}

func TestInitAndLoadSigner(t *testing.T) {
	t.Parallel()
	d := Dir(filepath.Join(t.TempDir(), "approver"))
	store := &MemoryStore{}
	public, err := Init(d, store, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Init(d, store, false); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second init = %v", err)
	}
	seed, err := LoadSigner(d, store)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := PublicFromSeed(seed)
	if !got.Equal(public) {
		t.Fatal("signer does not match the initialised key")
	}
	l, err := d.Local()
	if err != nil || l.PublicKey != FormatPublicKey(public) {
		t.Fatalf("local = %+v %v", l, err)
	}
	// 秘密鍵は状態のフォルダに書かない。
	entries, _ := os.ReadDir(string(d))
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(string(d), e.Name()))
		if strings.Contains(string(b), base64.StdEncoding.EncodeToString(seed)) || strings.Contains(string(b), base64.RawURLEncoding.EncodeToString(seed)) {
			t.Fatalf("seed written to %s", e.Name())
		}
	}
	newPublic, err := Init(d, store, true)
	if err != nil || newPublic.Equal(public) {
		t.Fatalf("forced init = %v %v", newPublic, err)
	}
	parsed, err := ParsePublicKey(FormatPublicKey(newPublic))
	if err != nil || !parsed.Equal(newPublic) {
		t.Fatalf("parse = %v %v", parsed, err)
	}
	for _, bad := range []string{"", "ssh-ed25519 AAAA", "ed25519:!!", "ed25519:AAAA"} {
		if _, err := ParsePublicKey(bad); err == nil {
			t.Fatalf("bad key %q parsed", bad)
		}
	}
}
