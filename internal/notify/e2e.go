package notify

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

// End-to-end encrypted push payloads, format "tpe1". The full specification with
// test vectors is docs/push-encryption.md; keep the two in sync.
//
//	eph      = fresh X25519 key pair per message
//	shared   = X25519(eph.private, device.public)
//	key      = HKDF-SHA256(ikm = shared, salt = eph.public || device.public, info = "tesymate push v1", 32 bytes)
//	nonce    = 24 random bytes
//	header   = 0x01 || eph.public
//	blob     = header || nonce || XChaCha20-Poly1305(key, nonce, plaintext, aad = header)
//	encoded  = base64url(blob), no padding
//
// The phone generates the device key pair and keeps the private key; the server stores only
// the public key, which the app sends over the server API when it pairs, never via the relay.

const (
	e2eVersion  byte = 1
	e2eInfo          = "tesymate push v1"
	e2eOverhead      = 1 + 32 + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
)

var errBadKey = errors.New("device public key must be 32 bytes of X25519")

// PushPayload is the plaintext JSON inside an encrypted push.
type PushPayload struct {
	V     int            `json:"v"`
	ID    string         `json:"id"`
	Type  string         `json:"type"`
	CarID int32          `json:"car_id,omitempty"`
	Title string         `json:"title"`
	Body  string         `json:"body"`
	TS    int64          `json:"ts"`
	Data  map[string]any `json:"data,omitempty"`
}

// ParseDevicePublicKey decodes a base64 (standard or URL, padded or not) X25519 public key.
func ParseDevicePublicKey(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			if _, err := ecdh.X25519().NewPublicKey(b); err != nil || len(b) != 32 {
				return nil, errBadKey
			}
			return b, nil
		}
	}
	return nil, errBadKey
}

// Seal encrypts plaintext for a device public key and returns the base64url blob.
func Seal(devicePub, plaintext []byte) (string, error) {
	return seal(rand.Reader, e2eInfo, devicePub, plaintext)
}

// SealWithInfo is Seal with another HKDF info string, so blobs made for one purpose (for
// example easy pairing, "tesymate pair v1") cannot be passed off as another.
func SealWithInfo(info string, devicePub, plaintext []byte) (string, error) {
	return seal(rand.Reader, info, devicePub, plaintext)
}

// seal takes the randomness source so test vectors can be reproduced.
func seal(rnd io.Reader, info string, devicePub, plaintext []byte) (string, error) {
	pub, err := ecdh.X25519().NewPublicKey(devicePub)
	if err != nil {
		return "", errBadKey
	}
	ephSeed := make([]byte, 32)
	if _, err := io.ReadFull(rnd, ephSeed); err != nil {
		return "", err
	}
	eph, err := ecdh.X25519().NewPrivateKey(ephSeed)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := io.ReadFull(rnd, nonce); err != nil {
		return "", err
	}
	key, err := deriveKey(info, eph, pub)
	if err != nil {
		return "", err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return "", err
	}
	header := append([]byte{e2eVersion}, eph.PublicKey().Bytes()...)
	out := make([]byte, 0, e2eOverhead+len(plaintext))
	out = append(out, header...)
	out = append(out, nonce...)
	out = aead.Seal(out, nonce, plaintext, header)
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// Open decrypts a blob with the device private key (the phone's side; used in tests and by
// the format document's reference implementation).
func Open(devicePriv []byte, encoded string) ([]byte, error) {
	return OpenWithInfo(e2eInfo, devicePriv, encoded)
}

// OpenWithInfo opens a blob sealed with SealWithInfo.
func OpenWithInfo(info string, devicePriv []byte, encoded string) ([]byte, error) {
	blob, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("tpe1: %w", err)
	}
	if len(blob) < e2eOverhead || blob[0] != e2eVersion {
		return nil, errors.New("tpe1: not a version 1 blob")
	}
	priv, err := ecdh.X25519().NewPrivateKey(devicePriv)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().NewPublicKey(blob[1:33])
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(eph)
	if err != nil {
		return nil, err
	}
	key, err := hkdfKey(info, shared, blob[1:33], priv.PublicKey().Bytes())
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce := blob[33 : 33+chacha20poly1305.NonceSizeX]
	return aead.Open(nil, nonce, blob[33+chacha20poly1305.NonceSizeX:], blob[:33])
}

func deriveKey(info string, eph *ecdh.PrivateKey, device *ecdh.PublicKey) ([]byte, error) {
	shared, err := eph.ECDH(device) // fails on an all-zero result (low-order point)
	if err != nil {
		return nil, err
	}
	return hkdfKey(info, shared, eph.PublicKey().Bytes(), device.Bytes())
}

func hkdfKey(info string, shared, ephPub, devicePub []byte) ([]byte, error) {
	salt := bytes.Join([][]byte{ephPub, devicePub}, nil)
	return hkdf.Key(sha256.New, shared, salt, info, chacha20poly1305.KeySize)
}

// SealPayload encrypts a PushPayload.
func SealPayload(devicePub []byte, p PushPayload) (string, error) {
	p.V = 1
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return Seal(devicePub, b)
}
