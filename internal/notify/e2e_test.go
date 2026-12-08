package notify

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// The vector from docs/push-encryption.md. The app's TypeScript and Swift
// implementations check the same values.
var vector = struct {
	devicePriv, devicePub, ephSeed, nonce, plaintext, blob string
}{
	devicePriv: "a8abababababababababababababababababababababababababababababab6b",
	devicePub:  "e3712d851a0e5d79b831c5e34ab22b41a198171de209b8b8faca23a11c624859",
	ephSeed:    "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100",
	nonce:      "000102030405060708090a0b0c0d0e0f1011121314151617",
	plaintext:  `{"v":1,"id":"5f1d7a3c9b2e4c8d","type":"charge_limit_reached","title":"Charging complete","body":"Reached the charge limit: 80%. Added 41.2 kWh.","ts":1764028800}`,
	blob:       "AYeWjBwWQr0GAPathpuI-SyWI9DfxE8B3v_iHJrdPcpfAAECAwQFBgcICQoLDA0ODxAREhMUFRYXvDad-Ab0I9-iuamtmq5ofngGzypAYv2ZnTkwAZ9wbKtex7ZPKoOMuNBxCffj8xZKWPIC4xy7adwHbKonJOGech_2LX_V8O_kE-51Nc2ZPuIbGESra9zciiKNn9RMgMu01b18fErHqQA4oT_SyrmxvDZhmdWcGl1jN7u_Nk6CqgT0300COi-R8vmQMnizUQopsZjAXb8PzxPvcGMIJDbWgJfUoNEN6Hq4vQUR8jThDTaI",
}

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealVector(t *testing.T) {
	pub := unhex(t, vector.devicePub)
	got, err := seal(bytes.NewReader(append(unhex(t, vector.ephSeed), unhex(t, vector.nonce)...)), e2eInfo, pub, []byte(vector.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	if got != vector.blob {
		t.Fatalf("blob mismatch:\n got %s\nwant %s", got, vector.blob)
	}
	pt, err := Open(unhex(t, vector.devicePriv), vector.blob)
	if err != nil || string(pt) != vector.plaintext {
		t.Fatalf("Open = %q, %v", pt, err)
	}
}

func TestSealRoundTripAndTamper(t *testing.T) {
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	blob, err := SealPayload(priv.PublicKey().Bytes(), PushPayload{ID: "x", Type: TypeTest, Title: "T", Body: "B"})
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Open(priv.Bytes(), blob)
	if err != nil {
		t.Fatal(err)
	}
	var p PushPayload
	if err := json.Unmarshal(pt, &p); err != nil || p.V != 1 || p.Title != "T" {
		t.Fatalf("payload %+v, %v", p, err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(blob)
	for _, i := range []int{0, 5, 40, len(raw) - 1} {
		bad := bytes.Clone(raw)
		bad[i] ^= 1
		if _, err := Open(priv.Bytes(), base64.RawURLEncoding.EncodeToString(bad)); err == nil {
			t.Errorf("flipping byte %d still opened", i)
		}
	}
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if _, err := Open(other.Bytes(), blob); err == nil {
		t.Error("opened with the wrong key")
	}
}

func TestParseDevicePublicKey(t *testing.T) {
	pub := unhex(t, vector.devicePub)
	for _, s := range []string{base64.StdEncoding.EncodeToString(pub), base64.RawURLEncoding.EncodeToString(pub)} {
		if got, err := ParseDevicePublicKey(s); err != nil || !bytes.Equal(got, pub) {
			t.Errorf("%s: %x %v", s, got, err)
		}
	}
	for _, s := range []string{"", "abc", base64.StdEncoding.EncodeToString(make([]byte, 31))} {
		if _, err := ParseDevicePublicKey(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
