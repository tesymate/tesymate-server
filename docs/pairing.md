# Easy pairing

- Status: implemented, 2026-12-08 (feature `pairing`)
- Implementations: this server, `internal/pairing` and `internal/httpapi/pairing.go`; the
  Tesymate app, `src/lib/pairing.ts`.

Easy pairing connects a phone without copying an API key. The phone shows a short code, the owner
approves it in the server's shell, and the phone receives its own API key.

## For owners

1. In the app, enter the server address and choose **Easy pairing**.
2. The app shows a code such as `ABCD-2345` and the command to run. Tap the command to copy it.
3. Run it on the server within one minute:

   ```bash
   docker compose exec tesymate tesymate-server keys pair ABCD-2345
   ```

   Without a code (`keys pair` alone) the command asks for it. Lower case, a space or no dash
   are fine. The shell shows which device asked and from which address, and creates a key named after the
   device (`--name "My phone"` sets another name, `--scopes read,live` other scopes; the default
   is `read,live,write`, like `keys create`).
4. The app connects within a few seconds. The key shows up in `keys list` like any other and is
   revoked the same way.

If the minute runs out, tap **New code** in the app. Pasting a key from `keys create` keeps
working as before.

## Why it is safe

- **The code gives nothing on its own.** It only tells the shell which waiting phone to approve.
  The key goes to the phone that asked for the code, which holds a secret claim handle (32 random
  bytes) and a private key that never leave it. Someone who sees the code cannot collect the key.
- **Approving needs the server's shell.** Whoever can run `keys pair` can already create keys.
- **The key never travels or rests in plaintext.** The phone makes a fresh X25519 key pair for each
  code. The server seals the new API key to its public key (format tpe1 from
  [push-encryption.md](push-encryption.md), with the info string `tesymate pair v1` instead of
  `tesymate push v1`) and stores only the sealed copy until the phone collects it. Pairing over
  plain `http://` on a home network therefore does not expose the key to someone listening.
  Every later request still sends the key in its `Authorization` header, so use HTTPS for anything
  reachable from the internet ([remote-access.md](remote-access.md)).
- **Short-lived and single-use.** A code must be approved within one minute. After approval the
  phone has five minutes to collect the key, once; a key that is never collected is revoked.
- **Limited.** `POST /v1/pairings` needs no API key, so it allows 5 codes at once and then one
  every 10 seconds per client address, and at most 50 codes waiting on the whole server.
- **Codes are easy to read and type**: 8 capital letters and digits without `I`, `L`, `O`, `0`
  and `1`, shown as `ABCD-2345`. Lower case, spaces and a missing dash are accepted in the shell.

## Protocol

```
app                                   server                         owner's shell
 │ POST /v1/pairings                    │                                  │
 │ {public_key, device_name}  ────────► │ store code, hash(id), public_key │
 │ ◄──────── 201 {id, code, expires_at} │                                  │
 │ show code                            │                                  │
 │                                      │ ◄──────── keys pair ABCD-2345    │
 │                                      │ create key, seal to public_key   │
 │ POST /v1/pairings/claim {id} ──────► │                                  │
 │ ◄──────── 200 {status: "approved",   │ delete the pairing               │
 │                key: <tpe1 blob>}     │                                  │
 │ open with the private key, connect   │                                  │
```

- `POST /v1/pairings` → `201 {id, code, expires_at}`. `public_key` is 32 bytes of X25519,
  base64. `device_name` (up to 60 characters) names the key; control characters are dropped.
  429 `rate-limited` with `Retry-After`; 503 `pairing-busy` when 50 codes are waiting.
- `POST /v1/pairings/claim` with `{id}`, about every two seconds → `200 {status: "pending",
  expires_at}` until approved, then once `200 {status: "approved", key, expires_at}`; afterwards,
  and for an expired or unknown `id`, 404 `pairing-not-found`. Unknown `status` values are to be
  treated as `pending`.
- Opening `key`: tpe1 with the pairing's private key and the info string `tesymate pair v1`. The
  plaintext is the API key (`tsm_…`).

## Compatibility

- An app without easy pairing keeps working: nothing it uses changed.
- An app with easy pairing and a server without it: `GET /v1/server` needs a key, so the app
  cannot read `features` before pairing. It calls `POST /v1/pairings` and reads `401`, `404` or
  `405` as "not supported", then asks the owner to update the server or use an API key.
- The `tesymate.pairings` table comes with migration 0002. An older server image ignores it.
