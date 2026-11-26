# OrbitX Call

Standalone Go HTTPS/WSS server for automatically paired browser calling sessions.

## Run

From this directory:

```sh
go mod tidy
go run .
```

By default the service listens on `0.0.0.0:8443`. Open `https://<server-ip>:8443` from both browsers. `CALL_ADDR` or `-addr` changes the listener. The server creates a self-signed certificate and key when `-cert` and `-key` are not supplied. Its SANs include the local interface IPs and host name detected at startup. Export the certificate and key as a pair:

```sh
go run . -addr 0.0.0.0:8443 -export-cert server.crt -export-key server.key
```

Import only `server.crt` into each client device's trusted certificate store, then open the site using an IP or host name listed in its SANs. Keep `server.key` private on the server and restrict access to it; the application writes it with owner-only permissions where supported. The generated certificate and key are new on each run; clients must trust the replacement certificate after a restart. If interface IPs change while the server is running, restart it to regenerate the SAN list.

For a stable certificate across restarts, provide a certificate and key instead:

```sh
go run . -addr 0.0.0.0:8443 -cert <path-to-server.crt> -key <path-to-server.key>
```

The certificate must include the host name or VPN/Wi-Fi IP used in the browser URL. A browser certificate warning or disabled camera/microphone permission cannot be bypassed by the application. Never copy `server.key` to client devices; clients need only the public certificate or the CA certificate that issued it.

## Automatic pairing

1. Both browsers open the same server URL.
2. Each chooses **A** or **B** and starts a session; no invite link is exchanged.
3. First-time devices automatically pair with the oldest waiting device using the opposite role. The server saves their pair ID and device-key fingerprints. Returning devices are matched only with their saved partner.
4. Either paired peer can message or start a call; incoming calls can be answered or declined. For an existing pair, the devices must select opposite roles.

There are no accounts or password prompts. Each browser creates a non-exportable ECDSA P-256 key in IndexedDB and signs a fresh server challenge at each connection. The server pins the public-key fingerprint and pairing in `peers.json` (override with `-peers-file` or `CALL_PEERS_FILE`). Keep this file and the browser's site storage; deleting either loses the saved pairing. A paired device may choose either role, but its partner must choose the opposite role. Remove the registry and clear the site's IndexedDB storage on both devices only when intentionally resetting all pairings.

This is trust-on-first-use (TOFU): after the initial pairing, a different device key cannot impersonate a pinned peer. The first pair is not proof of human identity; a reachable malicious client could race to become the first opposite-role device. Restrict access to the server and ensure only intended devices connect during first-time pairing. TLS must be trusted by both browsers to protect the connection to the server. TOFU cannot eliminate first-use impersonation without a pre-established identity or secret.

## Transport and network notes

- HTTPS serves the app and WSS carries pairing, chat, call controls, and the compressed live media stream. Both browsers only need to reach this Go server; they do not need a direct route to each other.
- Current Chrome and Edge browsers encode video as VP8 and audio as Opus with WebCodecs before sending binary WebSocket frames. The browser decodes the peer's frames locally. No WebRTC, ICE, STUN, or TURN is used.
- The Go server relays the compressed media between paired browsers over the same WSS connection. Ensure the server has enough network bandwidth for both incoming streams and both outgoing streams. Video is configured for 640x360 at 15 fps and 400 kbit/s; audio is Opus at 32 kbit/s per direction. The browser drops media frames if its WebSocket send buffer is congested.
- There is no fixed call-duration timeout. WebSocket keepalive pings are sent every 25 seconds, and the server only prunes rooms after all peers disconnect and the empty room has been idle for 24 hours. Audio playback uses a bounded worklet queue to avoid creating a Web Audio node for every codec packet during long calls; codec failures trigger coordinated automatic media-pipeline recovery while the call remains active.
- The remote video surface preserves the 16:9 VP8 frame aspect ratio rather than stretching frames to fill the available tile.
- WSS protects media in transit between each browser and the server, but the Go server can access the encoded audio/video; this is not end-to-end encryption. Restrict server access and use a certificate trusted by both browsers.
- The real-time browser encoder uses WebCodecs and an AudioWorklet, so a current Chrome/Edge build is required. Camera/microphone permissions still require HTTPS (except localhost).
- A trusted HTTPS certificate is required for browser camera/microphone permissions outside localhost. Both devices must trust the certificate and use a URL matching its subject alternative names.
- The server automatically queues first-time devices by role and permanently records each initial A/B pair. Later sessions require the pinned browser keys. The server is trusted for pairing, messaging, and media relay.
