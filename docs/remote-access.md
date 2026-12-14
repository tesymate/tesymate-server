# Remote access

The app talks to tesymate-server directly; there is no Tesymate cloud in between. When you
are away from home, your phone needs an HTTPS route to the server. You do **not** need to install
anything extra: if you already have a VPS, a domain or a reverse proxy, use it. Tunnels are an
alternative for people who cannot open ports.

| Option | Extra software | Open ports | Domain | Section |
|---|---|---|---|---|
| Local network only | none | none | no | `http://192.168.x.x:8080`, works only at home |
| **Built-in HTTPS** | none | 443 | yes (or DDNS) | [Built-in HTTPS](#built-in-https-no-proxy) |
| **Your reverse proxy** (nginx, Caddy, Traefik, Apache, NPM, Synology) | none if you already run one | 443 | yes (or DDNS) | [Reverse proxy](#reverse-proxy) |
| Tailscale | Tailscale | none | no | [Tailscale](#tailscale) |
| Cloudflare Tunnel | cloudflared | none | yes, on Cloudflare | [Cloudflare Tunnel](#cloudflare-tunnel) |

Whatever you choose:

- Set `PUBLIC_URL` to the address the phone uses (for example `https://tm-api.example.com`), so
  `doctor` can check that it is reachable. With `TLS_DOMAIN` this happens automatically.
- Only expose the API. Never publish PostgreSQL (5432) or Mosquitto (1883) to the internet.
- Use HTTPS for anything reachable from the internet: the API key travels in every request.

## Checklist for a server reachable from the internet

1. A DNS name pointing to the server: an `A`/`AAAA` record on your domain, or a free dynamic DNS
   name (DuckDNS, No-IP, your router's DDNS) for a home connection with a changing IP.
2. Port 443 reachable: firewall rule on the VPS (`ufw allow 443/tcp`), or port forwarding on the
   home router (external 443 → the server).
3. HTTPS terminated by the built-in server or by your proxy (below).
4. Test from mobile data (Wi-Fi off): `https://tm-api.example.com/v1/health` should return
   `{"status":"ok",…}` without a key.

## Built-in HTTPS (no proxy)

For a VPS or home server that runs nothing else on port 443. tesymate-server obtains and renews
a Let's Encrypt certificate itself. It uses the TLS-ALPN-01 challenge, so only port 443 is needed.

```yaml
services:
  tesymate:
    image: tesymate/tesymate:latest
    environment:
      # …database and MQTT variables as in the install guide…
      - TLS_DOMAIN=tm-api.example.com
      - TLS_EMAIL=you@example.com         # optional, for expiry notices from Let's Encrypt
    ports:
      - "443:8443"
    volumes:
      - tesymate-data:/data            # keeps certificates across restarts

volumes:
  tesymate-data:
```

The first request after start can take a few seconds while the certificate is issued. Keep the
volume: without it every restart requests a new certificate and you can hit Let's Encrypt rate
limits.

**Own certificate instead** (certbot, Synology, a company CA): mount the files and set
`TLS_CERT_FILE` and `TLS_KEY_FILE`. Renewed files are picked up within a minute, no restart needed.

```yaml
    environment:
      - TLS_CERT_FILE=/certs/fullchain.pem
      - TLS_KEY_FILE=/certs/privkey.pem
    volumes:
      - /etc/letsencrypt/live/tm-api.example.com:/certs:ro   # files must be readable by uid 65532
```

> certbot's `live/` folder contains symlinks into `archive/`; mount `/etc/letsencrypt` as a whole
> and point the variables at `/etc/letsencrypt/live/…` if the links do not resolve.

## Reverse proxy

Use this when you already run a proxy, for example in front of TeslaMate and Grafana. When the
proxy runs on the same host, publish the API only on localhost so it is not reachable around the
proxy:

```yaml
    ports:
      - "127.0.0.1:8080:8080"
```

If the proxy runs in the same Compose project or Docker network, skip `ports` and proxy to
`http://tesymate:8080`.

### Three things every proxy must get right

1. **No response buffering.** Live data uses Server-Sent Events (`/v1/cars/{id}/live`). A buffering
   proxy delays updates until the buffer fills. The server sends `X-Accel-Buffering: no`, which
   nginx honors; the settings below cover the rest.
2. **Long read timeout.** A live stream stays open for as long as the app is in the foreground.
   The server sends a heartbeat every 20 seconds; set the proxy timeout to at least a minute
   (an hour is fine).
3. **Leave the `Authorization` header alone.** The app sends `Authorization: Bearer tsm_…`. If the
   same host protects TeslaMate with basic auth or an SSO login (Authelia, Authentik, oauth2-proxy),
   **exclude the API path or subdomain from it**. Basic auth uses the same header, so the two
   cannot be combined, and the app cannot complete interactive logins.

### Real client address (`TRUSTED_PROXIES`)

The server blocks an address that sends too many invalid API keys (by default 10 within
10 minutes block it for 15 minutes, doubling on each repeat up to 24 hours) and limits the request
rate per address and per key. Behind a proxy every request comes from the proxy's address, so
without further setup **all clients share one address**: someone guessing keys would get your
own phone blocked too.

Tell the server which proxies to believe with `TRUSTED_PROXIES` (comma-separated addresses or
CIDRs). The server then reads the client from `X-Forwarded-For` (right to left, skipping trusted
proxies) or `X-Real-IP`. These headers are ignored from any other peer, so a client cannot forge
its address; the server logs a warning once when it ignores them.

| Setup | `TRUSTED_PROXIES` |
|---|---|
| Proxy on the same host, API published on `127.0.0.1:8080` | `127.0.0.1,::1` |
| Proxy in the same Docker network (nginx, NPM, Caddy, Traefik containers) | the network's subnet, e.g. `172.16.0.0/12` (`docker network inspect <name>` shows it) |
| Proxy on another machine in the LAN, e.g. Synology DSM | that machine, e.g. `192.168.1.10` |
| Cloudflare Tunnel (`cloudflared` container next to the server) | the Docker subnet as above; `cloudflared` sends `X-Forwarded-For` |
| Tailscale, or the built-in HTTPS without a proxy | leave empty |

For example, nginx on the host in front of the API at `https://teslamate.example.com/tesymate/`:

```yaml
    environment:
      - PUBLIC_URL=https://teslamate.example.com/tesymate
      - TRUSTED_PROXIES=127.0.0.1,::1
    ports:
      - "127.0.0.1:8080:8080"
```

The proxy must pass the header: nginx needs
`proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` (in the examples below); Caddy,
Traefik, Nginx Proxy Manager, Synology DSM and `cloudflared` send it by default. Only trust the
proxy itself, never a wide range that ordinary clients can connect from. A blocked or limited
client gets `429 Too Many Requests` with `Retry-After`. Thresholds: `AUTH_*` and `RATE_LIMIT_*`
in the [README](../README.md#configuration).

### nginx

A dedicated subdomain (recommended):

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name tm-api.example.com;

    ssl_certificate     /etc/letsencrypt/live/tm-api.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/tm-api.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        proxy_buffering off;          # live updates
        proxy_read_timeout 1h;
    }
}
```

Get the certificate with `certbot --nginx -d tm-api.example.com`.

Under a path of an existing site, for example next to a TeslaMate that uses basic auth:

```nginx
location /tesymate/ {
    auth_basic off;                   # the API authenticates with its own key
    proxy_pass http://127.0.0.1:8080/;   # trailing slash strips /tesymate
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
```

Then `PUBLIC_URL=https://teslamate.example.com/tesymate`.

### Caddy

Caddy obtains certificates automatically.

```caddyfile
tm-api.example.com {
	reverse_proxy 127.0.0.1:8080 {
		flush_interval -1
	}
}
```

Under a path: `handle_path /tesymate/* { reverse_proxy … }` with the same `flush_interval`.

### Traefik

Labels on the `tesymate` service (Traefik streams SSE without extra settings):

```yaml
    labels:
      - traefik.enable=true
      - traefik.http.routers.tesymate.rule=Host(`tm-api.example.com`)
      - traefik.http.routers.tesymate.entrypoints=websecure
      - traefik.http.routers.tesymate.tls.certresolver=letsencrypt
      - traefik.http.services.tesymate.loadbalancer.server.port=8080
```

Do not attach a `basicauth` or `forwardauth` middleware to this router.

### Apache

```apache
<VirtualHost *:443>
    ServerName tm-api.example.com
    SSLEngine on
    SSLCertificateFile    /etc/letsencrypt/live/tm-api.example.com/fullchain.pem
    SSLCertificateKeyFile /etc/letsencrypt/live/tm-api.example.com/privkey.pem

    ProxyPreserveHost On
    ProxyTimeout 3600
    ProxyPass        / http://127.0.0.1:8080/ flushpackets=on
    ProxyPassReverse / http://127.0.0.1:8080/
</VirtualHost>
```

Requires `mod_proxy`, `mod_proxy_http` and `mod_ssl`. Disable `mod_deflate` for this host if live
updates arrive in bursts.

### Nginx Proxy Manager

1. Hosts → Proxy Hosts → Add: domain `tm-api.example.com`, scheme `http`, forward host
   `tesymate` (same Docker network) or the server IP, port `8080`.
2. SSL tab: request a Let's Encrypt certificate, enable Force SSL and HTTP/2.
3. Advanced tab:

   ```nginx
   proxy_buffering off;
   proxy_read_timeout 1h;
   ```

4. Do not set an Access List on this host.

### Synology DSM

1. Control Panel → Login Portal → Advanced → Reverse Proxy → Create.
2. Source: HTTPS, hostname `tm-api.example.com`, port 443. Destination: HTTP, `localhost`, port 8080.
3. Custom Header → Create → WebSocket (this also turns off buffering for streaming responses).
4. Control Panel → Security → Certificate: add a Let's Encrypt certificate for the hostname and
   assign it to the reverse proxy entry.

### Web app (CORS)

The web app runs in a browser, which asks the server for permission before calling it (CORS).
The server allows any origin by default, so no setting is needed. This is safe because requests
are authorized by the API key, which a browser never sends on its own.

To restrict it, set `CORS_ORIGINS` to a comma-separated list of origins, or `none` to block all
browser access. Native apps are not affected either way.

## Tailscale

For people who do not want any open port.

1. Install Tailscale on the server host (or run the `tailscale/tailscale` container) and on the phone.
2. Enable MagicDNS and HTTPS certificates in the Tailscale admin console.
3. `tailscale serve --bg 8080` exposes the API at `https://<host>.<tailnet>.ts.net`.
4. `PUBLIC_URL=https://<host>.<tailnet>.ts.net`

Nothing is reachable from the public internet; the phone must have Tailscale connected.

## Cloudflare Tunnel

For home connections behind CGNAT, where port forwarding is impossible.

```yaml
services:
  cloudflared:
    image: cloudflare/cloudflared:latest
    restart: unless-stopped
    command: tunnel run
    environment:
      - TUNNEL_TOKEN=${CF_TUNNEL_TOKEN}
```

In the Zero Trust dashboard, add a public hostname such as `tm-api.example.com` →
`http://tesymate:8080`. Do not put Cloudflare Access login screens in front of the API: the app
authenticates with its API key and cannot complete an interactive login.

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| Works at home, not on mobile data | DNS points to a private IP, port 443 not forwarded, or firewall |
| "Key rejected" only through the proxy | Basic auth or SSO on the proxy replaces the `Authorization` header |
| The app says "Too many attempts" | The address sent too many invalid keys or requests and is blocked for a while (`429`). Behind a proxy without `TRUSTED_PROXIES` all clients share the proxy's address; see [Real client address](#real-client-address-trusted_proxies) |
| Data loads but live values update late or in bursts | Proxy buffering or compression on the SSE response |
| Live view reconnects every 60 seconds | Proxy read timeout too short |
| Web app: "could not reach the server", log shows `OPTIONS … 401` | `CORS_ORIGINS` is set and does not include the web app's origin |
| Certificate error in the app | Self-signed certificate; use Let's Encrypt (built-in or via the proxy) |
| Built-in HTTPS: "acme" errors in the log | Port 443 not reachable from the internet, or DNS not pointing to this host yet |
