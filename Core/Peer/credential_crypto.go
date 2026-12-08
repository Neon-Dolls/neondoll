package peer

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"golang.org/x/crypto/argon2"
	"strconv"
	"strings"
	"time"
)

func HashPassphrase(passphrase string) ([]byte, error) {
	if len(passphrase) < 12 || len(passphrase) > 1024 {
		return nil, ErrInvalidCredential
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	hash := argon2.IDKey([]byte(passphrase), salt, 3, 64*1024, 2, 32)
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	return []byte(fmt.Sprintf("$argon2id$v=19$m=65536,t=3,p=2$%s$%s", enc.EncodeToString(salt), enc.EncodeToString(hash))), nil
}
func VerifyPassphrase(encoded []byte, passphrase string) bool {
	parts := strings.Split(string(encoded), "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	dec := base32.StdEncoding.WithPadding(base32.NoPadding)
	salt, e1 := dec.DecodeString(parts[4])
	want, e2 := dec.DecodeString(parts[5])
	if e1 != nil || e2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(passphrase), salt, 3, 64*1024, 2, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}
func NormalizeTOTPSecret(secret string) ([]byte, error) {
	value := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(value)
	if err != nil || len(seed) < 16 {
		return nil, ErrInvalidCredential
	}
	return seed, nil
}
func VerifyTOTP(seed []byte, code string, at time.Time, lastAccepted int64) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	if _, err := strconv.Atoi(code); err != nil {
		return 0, false
	}
	step := at.UTC().Unix() / 30
	for _, candidate := range []int64{step, step - 1, step + 1} {
		if candidate <= lastAccepted {
			continue
		}
		var msg [8]byte
		binary.BigEndian.PutUint64(msg[:], uint64(candidate))
		mac := hmac.New(sha1.New, seed)
		_, _ = mac.Write(msg[:])
		sum := mac.Sum(nil)
		off := sum[len(sum)-1] & 15
		value := (binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff) % 1000000
		if subtle.ConstantTimeCompare([]byte(fmt.Sprintf("%06d", value)), []byte(code)) == 1 {
			return candidate, true
		}
	}
	return 0, false
}
func sealCredential(key, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}
func openCredential(key, sealed []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, ErrInvalidCredential
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize() {
		return nil, ErrInvalidCredential
	}
	return gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], nil)
}
