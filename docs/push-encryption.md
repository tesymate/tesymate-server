# Push encryption format "tpe1"

- Status: implemented, 2026-11-25
- Implementations: this server, `internal/notify/e2e.go` (seal, open); the Tesymate app
  `src/lib/pushCrypto.ts` (open), iOS Notification Service Extension
  `plugins/notification-service/TPE1.swift` (open). Each checks the vector below in its tests
  (`go test ./internal/notify/`, `npm test`, `npm run check:push-swift`).

## Why

Notification content (charge level, a window left open, the car's name) comes from the owner's
TeslaMate data, and that data must never reach Tesymate infrastructure in readable form. The
owner's server encrypts each notification for each paired phone; the relay, APNs and FCM only
carry ciphertext.

## Keys

- **Device key**: an X25519 key pair the app generates on the phone (32 random bytes as the
  secret; the public key is X25519(secret, 9)). The secret stays on the phone:
  - iOS: keychain, `AFTER_FIRST_UNLOCK`, shared access group `<team ID>.com.tesymate.shared`,
    account `tesymate.push.key.v1`, value the base64 secret, so the Notification Service
    Extension can read it while the phone is locked.
  - Android: Keystore-backed secure storage, same key name.
- The public key goes to the owner's server only, with the server API key, when the app pairs
  (`POST /v1/notifications/devices`, base64). It never passes through the relay.
- Re-pairing replaces the key. Signing out deletes it on the phone.

## Sealing (server)

For each message and each device:

```
eph       = fresh X25519 key pair (32 random bytes)
shared    = X25519(eph.secret, device.public)          reject an all-zero result
key       = HKDF-SHA256(ikm  = shared,
                        salt = eph.public || device.public,     (64 bytes)
                        info = "tesymate push v1",              (ASCII, 16 bytes)
                        L    = 32)
nonce     = 24 random bytes
header    = 0x01 || eph.public                           (33 bytes)
ct        = XChaCha20-Poly1305-Seal(key, nonce, plaintext, aad = header)   (ciphertext || 16-byte tag)
blob      = header || nonce || ct
encoded   = base64url(blob) without padding
```

Opening reverses it: check the version byte, take `eph.public` from the header, derive the same
key with the device secret, and open with the header as associated data. Any change to the
version, the ephemeral key, the nonce or the ciphertext makes opening fail.

Size: 73 bytes of overhead before base64. A typical message (≈ 250 bytes of JSON) becomes about
430 characters, well inside the 4 KB APNs and FCM limits. The relay refuses ciphertexts over
3000 characters.

## Plaintext

UTF-8 JSON:

| Field | Type | Meaning |
|---|---|---|
| `v` | number | 1 |
| `id` | string | Event ID (also the relay's replay key and the collapse ID) |
| `type` | string | Event type, open list (tesymate-server `docs/notifications.md`) |
| `car_id` | number | Optional; absent for server-wide events |
| `title`, `body` | string | Text to show, already in the owner's language |
| `ts` | number | Unix seconds of the event |
| `data` | object | Optional values the message mentions |

Readers ignore unknown fields.

## Transport

- iOS (APNs): an alert push with placeholder text ("Tesymate" / "New notification"),
  `mutable-content: 1`, and the encoded blob under the top-level key `e`. The Notification
  Service Extension replaces title and body; if it cannot (no key yet), the placeholder shows.
- Android (FCM HTTP v1): a high-priority data message `{"e": "<encoded blob>"}`. The app decrypts
  it, in a headless task when it is not running, and posts the notification itself.

Plain-text content-free wake-ups were rejected: many servers sit behind a VPN, so the phone could
not fetch the content when it is away from home.

## Test vector

All values hex unless noted.

| Item | Value |
|---|---|
| Device secret | `a8abababababababababababababababababababababababababababababab6b` |
| Device public | `e3712d851a0e5d79b831c5e34ab22b41a198171de209b8b8faca23a11c624859` |
| Ephemeral secret | `1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100` |
| Ephemeral public | `87968c1c1642bd0600f6ad869b88f92c9623d0dfc44f01deffe21c9add3dca5f` |
| Shared secret | `35eaf9fe9b99f293098d9a9ff4e8c70249d942df88395d4404a6136e9c730f2d` |
| Key (HKDF output) | `96486c5a83b50b8653667469da81ae8f29f807abd7339ecc632aa8ba83d5d0d2` |
| Nonce | `000102030405060708090a0b0c0d0e0f1011121314151617` |

Plaintext (UTF-8):

```
{"v":1,"id":"5f1d7a3c9b2e4c8d","type":"charge_limit_reached","title":"Charging complete","body":"Reached the charge limit: 80%. Added 41.2 kWh.","ts":1764028800}
```

Encoded blob:

```
AYeWjBwWQr0GAPathpuI-SyWI9DfxE8B3v_iHJrdPcpfAAECAwQFBgcICQoLDA0ODxAREhMUFRYXvDad-Ab0I9-iuamtmq5ofngGzypAYv2ZnTkwAZ9wbKtex7ZPKoOMuNBxCffj8xZKWPIC4xy7adwHbKonJOGech_2LX_V8O_kE-51Nc2ZPuIbGESra9zciiKNn9RMgMu01b18fErHqQA4oT_SyrmxvDZhmdWcGl1jN7u_Nk6CqgT0300COi-R8vmQMnizUQopsZjAXb8PzxPvcGMIJDbWgJfUoNEN6Hq4vQUR8jThDTaI
```

Implementers without XChaCha20 (CryptoKit): XChaCha20-Poly1305(key, n24) is ChaCha20-Poly1305
(IETF, 12-byte nonce) with key `HChaCha20(key, n24[0..16])` and nonce `00000000 || n24[16..24]`.
The Swift check also verifies HChaCha20 against draft-irtf-cfrg-xchacha section 2.2.1.

## Changing the format

A new format gets a new version byte and a new `info` string. The server keeps sending version 1
until the app announces support for the next one at pairing; readers reject versions they do not
know, so an older app shows the placeholder instead of garbage.
