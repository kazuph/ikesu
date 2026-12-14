// Package approver は、ほかのマシンの guard の判断待ちへ、手元の登録済みブリッジ（判断待ちパネル・
// Slack・Android）で人が出した承認を、署名して届ける仕組み（2026-12-14 店長の決定）。
//
// 流れ:
//   - ブリッジの動くマシン（Mac）で `ikesu guard approver init` が Ed25519 の鍵の組を作る。秘密鍵は
//     macOS の鍵束（KeychainService、アカウントはそのマシンの ID）にだけ置き、ファイルには書かない。
//   - 判断待ちのあるマシンで、人が `ikesu guard approver trust <公開鍵>` を実行し、信頼する鍵に加える
//     （ペイン・job からは断る。サーバーが人の窓口かを確かめる）。
//   - 人がブリッジで承認すると、ブリッジの子の ikesu（手元のサーバーが登録済みブリッジの子孫と確かめた
//     もの）が {相手のマシンの ID・判断待ちの ID・選択肢・回答の文字・発行時刻・使い捨ての値} に署名し、
//     ssh で `ikesu decision answer --signed <blob>` を送る。
//   - 相手のサーバーは、信頼する鍵の署名・5分以内の発行・自分のマシン宛て・待っている判断待ち・
//     出した選択肢・初めて見る使い捨ての値、の全部がそろうときだけ、人の窓口からの承認と見なす。
package approver

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// KeychainService は、秘密鍵を置く鍵束の項目のサービス名。
const KeychainService = "ikesu-guard-approver"

// PublicKeyPrefix は、公開鍵の文字表現の前置き。
const PublicKeyPrefix = "ed25519:"

// MaxAge は、署名した回答を受け付ける発行からの時間。
const MaxAge = 5 * time.Minute

// MaxSkew は、発行時刻が受け取る側の時計より進んでいてもよい幅（時計のずれ）。
const MaxSkew = time.Minute

// maxBlob は、署名つきの回答の文字数の上限。
const maxBlob = 16 * 1024

// signContext は、署名する内容の前に付ける区切り（ほかの用途の署名と取り違えないため）。
const signContext = "ikesu guard approver v1\x00"

var (
	ErrKeyNotFound = errors.New("approver key not found")
	ErrKeyExists   = errors.New("approver key already exists")
	ErrUntrusted   = errors.New("signed answer: key is not trusted on this machine")
	ErrSignature   = errors.New("signed answer: signature does not verify")
	ErrExpired     = errors.New("signed answer: issued too long ago (or too far in the future)")
	ErrReplay      = errors.New("signed answer: nonce was already used")
	ErrMalformed   = errors.New("signed answer: malformed")
)

// Claim は署名する内容。
type Claim struct {
	Version int `json:"v"`
	// Machine は、回答を受けるマシンの ID（そのサーバーの guard-approver/machine-id）。
	Machine string `json:"machine"`
	// Decision は判断待ちの ID。
	Decision string `json:"decision"`
	// Option は選んだ選択肢の ID（1つだけ）。
	Option string `json:"option"`
	// Text は回答に添える文字（無ければ空）。
	Text string `json:"text,omitempty"`
	// IssuedAt は発行時刻（unix ミリ秒）。
	IssuedAt int64 `json:"issued_at_ms"`
	// Nonce は使い捨ての乱数（16バイトの16進）。
	Nonce string `json:"nonce"`
}

type envelope struct {
	Claim []byte `json:"claim"`
	Key   []byte `json:"key"`
	Sig   []byte `json:"sig"`
}

// NewNonce は使い捨ての値を作る。
func NewNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// FormatPublicKey は公開鍵を文字にする。
func FormatPublicKey(key ed25519.PublicKey) string {
	return PublicKeyPrefix + base64.RawURLEncoding.EncodeToString(key)
}

// ParsePublicKey は FormatPublicKey の文字を公開鍵に戻す。
func ParsePublicKey(text string) (ed25519.PublicKey, error) {
	raw, ok := strings.CutPrefix(strings.TrimSpace(text), PublicKeyPrefix)
	if !ok {
		return nil, fmt.Errorf("approver key must start with %q", PublicKeyPrefix)
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("approver key is not a valid Ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// GenerateSeed は新しい秘密鍵（Ed25519 の seed）と公開鍵を作る。
func GenerateSeed() (seed []byte, public ed25519.PublicKey, err error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	return private.Seed(), public, nil
}

// PublicFromSeed は seed の公開鍵。
func PublicFromSeed(seed []byte) (ed25519.PublicKey, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("approver key has the wrong size")
	}
	private := ed25519.NewKeyFromSeed(seed)
	defer clear(private)
	return publicOf(private), nil
}

// publicOf は秘密鍵の後半（公開鍵）の写し。ed25519 の秘密鍵は seed と公開鍵をこの順に並べたもの。
func publicOf(private ed25519.PrivateKey) ed25519.PublicKey {
	return append(ed25519.PublicKey(nil), private[ed25519.SeedSize:]...)
}

func (c Claim) validate() error {
	if c.Version != 1 || c.Machine == "" || c.Decision == "" || c.Option == "" || c.IssuedAt <= 0 {
		return ErrMalformed
	}
	if n, err := hex.DecodeString(c.Nonce); err != nil || len(n) != 16 {
		return ErrMalformed
	}
	return nil
}

// Sign は seed で claim に署名し、送る文字（blob）を返す。
func Sign(seed []byte, c Claim) (string, error) {
	if len(seed) != ed25519.SeedSize {
		return "", errors.New("approver key has the wrong size")
	}
	c.Version = 1
	if err := c.validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	private := ed25519.NewKeyFromSeed(seed)
	defer clear(private)
	sig := ed25519.Sign(private, append([]byte(signContext), body...))
	out, err := json.Marshal(envelope{Claim: body, Key: publicOf(private), Sig: sig})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(out), nil
}

func decode(blob string) (envelope, Claim, error) {
	if blob == "" || len(blob) > maxBlob {
		return envelope{}, Claim{}, ErrMalformed
	}
	raw, err := base64.RawURLEncoding.DecodeString(blob)
	if err != nil {
		return envelope{}, Claim{}, ErrMalformed
	}
	var e envelope
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&e); err != nil || len(e.Key) != ed25519.PublicKeySize || len(e.Sig) != ed25519.SignatureSize {
		return envelope{}, Claim{}, ErrMalformed
	}
	var c Claim
	d = json.NewDecoder(bytes.NewReader(e.Claim))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return envelope{}, Claim{}, ErrMalformed
	}
	if err := c.validate(); err != nil {
		return envelope{}, Claim{}, err
	}
	return e, c, nil
}

// Inspect は blob の中身を、署名を確かめずに読む（送る側の CLI が回答の形を作るため）。
// 受け付けてよいかは Verify で決める。
func Inspect(blob string) (Claim, error) {
	_, c, err := decode(blob)
	return c, err
}

// Verify は blob の署名が trusted のどれかの鍵のもので、発行が now から MaxAge 以内（先の時刻は
// MaxSkew まで）かを確かめ、中身と署名した鍵を返す。宛先・判断待ち・選択肢・使い捨ての値は
// 呼び出し側（サーバー）が確かめる（CheckTarget・NonceStore）。
func Verify(blob string, trusted []ed25519.PublicKey, now time.Time) (Claim, ed25519.PublicKey, error) {
	e, c, err := decode(blob)
	if err != nil {
		return Claim{}, nil, err
	}
	key := ed25519.PublicKey(e.Key)
	known := false
	for _, t := range trusted {
		if len(t) == ed25519.PublicKeySize && bytes.Equal(t, key) {
			known = true
		}
	}
	if !known {
		return Claim{}, nil, ErrUntrusted
	}
	if !ed25519.Verify(key, append([]byte(signContext), e.Claim...), e.Sig) {
		return Claim{}, nil, ErrSignature
	}
	issued := time.UnixMilli(c.IssuedAt)
	if issued.After(now.Add(MaxSkew)) || now.Sub(issued) > MaxAge {
		return Claim{}, nil, ErrExpired
	}
	return c, key, nil
}

// NonceExpiry は、使い捨ての値を覚えておく期限（この後は Verify が時刻で断る）。
func (c Claim) NonceExpiry() time.Time {
	return time.UnixMilli(c.IssuedAt).Add(MaxAge + MaxSkew)
}

// CheckTarget は、claim が machine の判断待ち decision の選択肢 option（と文字 text）に対する
// ものかを確かめる。
func CheckTarget(c Claim, machine, decision, option, text string) error {
	switch {
	case machine == "" || c.Machine != machine:
		return errors.New("signed answer: issued for another machine")
	case c.Decision != decision:
		return errors.New("signed answer: issued for another decision")
	case c.Option != option:
		return errors.New("signed answer: issued for another option")
	case c.Text != text:
		return errors.New("signed answer: text does not match the signed text")
	}
	return nil
}

// KeyStore は秘密鍵（Ed25519 の seed）を置く場所。
type KeyStore interface {
	// Save は新しく置く。既にあれば ErrKeyExists。
	Save(account string, secret []byte) error
	// Load は読む。無ければ ErrKeyNotFound。
	Load(account string) ([]byte, error)
	// Delete は消す。無ければ ErrKeyNotFound。
	Delete(account string) error
}

// MemoryStore はテスト用の KeyStore。
type MemoryStore struct{ items map[string][]byte }

func (m *MemoryStore) Save(account string, secret []byte) error {
	if m.items == nil {
		m.items = map[string][]byte{}
	}
	if _, ok := m.items[account]; ok {
		return ErrKeyExists
	}
	m.items[account] = append([]byte(nil), secret...)
	return nil
}

func (m *MemoryStore) Load(account string) ([]byte, error) {
	v, ok := m.items[account]
	if !ok {
		return nil, ErrKeyNotFound
	}
	return append([]byte(nil), v...), nil
}

func (m *MemoryStore) Delete(account string) error {
	if _, ok := m.items[account]; !ok {
		return ErrKeyNotFound
	}
	delete(m.items, account)
	return nil
}
