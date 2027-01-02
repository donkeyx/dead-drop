# dead-drop

```
╭──────────────────────────────────────╮
│   🐴 DonkeyX's dead-drop             │
╰──────────────────────────────────────╯

        //\\
       (/oo\)   .--------.
       (____)  | SEALED  |
        /||\   '--------'
       //||\\   📦 burn after read
      ^^ ^^ ^^
   "Encrypt first. Leave the key in the fragment."
```

A dead drop for secrets. The browser (or CLI) encrypts **before** upload. The key lives in the URL fragment (`#...`), which never goes to the server. All the operator holds is ciphertext.

Handy when a password-manager share isn't an option — an API token, a private key, a small kubeconfig — or you just need to move a secret between your own devices. Don't paste it into Slack or Discord and use the channel as a clipboard; those histories keep a copy. Burn-after-read and a short TTL are on by default so the drop doesn't hang around.

**Browser:** [drop.donkeyx.dev](https://drop.donkeyx.dev/) — you trust the JS we serve. **CLI:** encrypt on your machine (`get` a hosted drop, or `put` to a server you run). **Your own instance:** Docker / Helm. See [Not magic](#not-magic).

```
https://your.host/s/<id>#<key>
         ↑ server knows id     ↑ never sent to the server
```

Same donkey stable as [tcp-wait](https://github.com/donkeyx/tcp-wait) / [cluster-utils-api](https://github.com/donkeyx/cluster-utils-api) — this one’s the “pass a secret without the host reading it” bit.

| hosted | https://drop.donkeyx.dev/ |
| dockerhub | https://hub.docker.com/r/donkeyx/dead-drop |
| ghcr | `ghcr.io/donkeyx/dead-drop` |
| helm | `oci://ghcr.io/donkeyx/charts/dead-drop` |
| design | [DESIGN.md](DESIGN.md) |

## Leave a drop

**Browser:** [drop.donkeyx.dev](https://drop.donkeyx.dev/) — type a secret or attach a file (max 16 MiB), copy the link. Encryption is WASM in the page. Hosted **create** is browser-only (Cloudflare Turnstile). Same UI if you self-host.

**CLI** (install latest, checksummed):

```bash
curl -fsSL https://raw.githubusercontent.com/donkeyx/dead-drop/master/install.sh | sh
# PREFIX=~/.local/bin VERSION=v0.4.0 sh install.sh   # pin / custom path
```

```bash
# receive a drop (hosted get is fine)
dead-drop get -out secret.txt 'https://drop.donkeyx.dev/s/ID#KEY'

# leave a drop on a server *you* run (not turnstile)
dead-drop put -server http://127.0.0.1:8080 -in secret.txt

# offline, no network
dead-drop seal -in secret.txt -out secret.seal -key-out secret.key
dead-drop open -in secret.seal -out secret.txt -key-file secret.key
```

`go install github.com/donkeyx/dead-drop/cmd/dead-drop@latest` if you already have Go. Pipe-to-sh is convenience — pin `VERSION` or read `install.sh` first. SHA256 is always checked. If `gh` is on your PATH, `install.sh` also verifies GitHub artifact attestations (`SKIP_ATTEST=1` to skip).

**curl** the API with a blob you already sealed (`Content-Type: application/octet-stream`, `X-Seal-TTL`, `X-Seal-Burn`). Prefer `dead-drop put` unless you are wiring something else.

Passphrases come from the environment, never argv:

```bash
export DEADDROP_PASS='correct horse'
./bin/dead-drop seal -in f -out f.seal -key-out k -passphrase-env DEADDROP_PASS
```

Burn-after-read is **on** by default. A concurrent burn `Take` has one winner; a failed response after `Take` still consumes the drop.

## Not magic

| Server has | Server does not have |
|------------|----------------------|
| Ciphertext, TTL, burn flag | Plaintext |
| Size / timestamps | Fragment key (`#…`) |

If you use the **hosted UI**, you still trust the JS/WASM we serve. XSS or a malicious deploy can steal keys. The CLI encrypts on your machine; hosted create still needs the browser because of the human check. Self-host if you do not trust this origin.

No CORS. No accounts. No “zero-knowledge” badge — just client-side encryption and an operator who cannot read the disk.

## Run your own

Single node (SQLite or filesystem — one writer, one data dir):

```bash
make wasm
./bin/dead-drop serve -addr :8080 -data ./data -store sqlite
```

Replicas need Postgres (`DEADDROP_STORE=postgres` + `DEADDROP_DATABASE_URL`). That keeps `Take` atomic across pods. The rate limiter is still per-pod.

```bash
docker pull ghcr.io/donkeyx/dead-drop:latest
docker pull docker.io/donkeyx/dead-drop:latest
```

The image is distroless and runs as uid 10001: there is no shell, so use `kubectl debug` instead of `kubectl exec ... -- sh`. The default store is SQLite in `/app/data`, which uid 10001 cannot create in the image, so mount a writable volume owned by uid 10001 at `/app/data`, or use Postgres.

Helm chart, probes, and the values overlay: [deploy/helm/dead-drop/README.md](deploy/helm/dead-drop/README.md).

i cut `vX.Y.Z-rc.N` first. that publishes the rc image, chart and cli pre-release. then i run **Promote** with that rc tag. promote retags the same digest to `vX.Y.Z` / `latest`, copies the rc assets, then deploys. **Run workflow** on Release still redeploys an existing tag — see the chart README.

```bash
kubectl create secret generic dead-drop-db \
  -n dead-drop \
  --from-literal=database-url='postgres://deaddrop:password@postgres.example/deaddrop?sslmode=require'

cp deploy/helm/dead-drop/values.example.yaml deploy/helm/dead-drop/values.local.yaml
helm upgrade --install dead-drop oci://ghcr.io/donkeyx/charts/dead-drop \
  --version 0.4.0 \
  -n dead-drop --create-namespace \
  -f deploy/helm/dead-drop/values.local.yaml
```

Health: `GET /healthz`, `GET /startupz`, `GET /readyz`.

## CLI flags

Run `dead-drop <cmd> -h` for the full list. The handy ones:

| command | flags |
|---------|-------|
| `seal` | `-in` / `-out` (`-` for stdin/stdout), `-key-out` or `-key-stdout`, `-passphrase-env`, `-strong`, `-name`, `-ct` |
| `open` | `-in` / `-out`, `-key` or `-key-file` (prefer the file), `-passphrase-env` |
| `put` | `-server` (or `DEADDROP_SERVER`), `-in` or `-file`, `-ttl` (default `24h`), `-burn` (default `true`), `-passphrase-env`, `-strong`, `-name`, `-ct` |
| `get` | `-server` (only needed if you pass a bare id), `-out` (default stdout), `-key` / `-key-file` if the key isn't in the fragment, `-passphrase-env` |
| `serve` | `-addr`, `-data`, `-static`, `-store` (`sqlite`, `fs` or `postgres`), `-database-url` |
| `expire` | `-data`, `-store` (`sqlite`, `fs` or `postgres`), `-database-url` |
| `migrate` | `-database-url` (default `DEADDROP_DATABASE_URL`). applies pending Postgres migrations |

`-strong` only does something when a passphrase is set — it bumps the Argon2 cost.

## Server config

`serve` reads `DEADDROP_*` from the env. Flags win over env.

| env | default | what it does |
|-----|---------|--------------|
| `DEADDROP_ADDR` | `:8080` | listen address |
| `DEADDROP_STORE` | `sqlite` | `sqlite`, `fs` or `postgres` |
| `DEADDROP_DATA` | `./data` | data dir for sqlite / fs |
| `DEADDROP_DATABASE_URL` | | Postgres URL, required when store is `postgres` |
| `DEADDROP_AUTO_MIGRATE` | `true` | run Postgres migrations when `serve` / `expire` start. the Helm chart sets `false`, the migrate hook Job runs them instead |
| `DEADDROP_MIGRATION_LOCK_TIMEOUT` | `5s` | how long a migration waits for a table lock |
| `DEADDROP_STATIC` | `./web/static` | UI assets (the image ships them in `/app/web/static`) |
| `DEADDROP_MAX_BYTES` | `16777216` (16 MiB) | max blob size |
| `DEADDROP_DEFAULT_TTL` / `DEADDROP_MIN_TTL` / `DEADDROP_MAX_TTL` | `24h` / `5m` / `168h` | TTL bounds |
| `DEADDROP_METRICS_ADDR` | off | separate listener for `/metrics`, e.g. `:9090` |
| `DEADDROP_TRUST_PROXY` + `DEADDROP_TRUSTED_PROXIES` | `false` | trust forwarded client IPs, only from these CIDRs (fails closed without the list). `X-Forwarded-For` is read from the right, skipping trusted hops. turn it on behind an ingress or tunnel, or every client shares one rate-limit bucket |
| `DEADDROP_MAX_TOTAL_BYTES` | `2147483648` (2 GiB) | cap on the bytes of all live drops. creates past it get `507` with error `capacity`. `0` = no cap |
| `DEADDROP_CREATE_BYTES_PER_IP` | `134217728` (128 MiB) | bytes one client can create per 15 minutes, `429` past it. IPv6 clients count per /64. `0` = no budget |
| `DEADDROP_LARGE_TRANSFERS` | `2` | reads/creates of drops over 1 MiB that run at once. others wait up to 10s, then get `503` error `busy` with `Retry-After`. `0` = no limit |
| `DEADDROP_DB_MAX_CONNS` | `10` | Postgres connections per process |
| `DEADDROP_TURNSTILE_SITE_KEY` + `DEADDROP_TURNSTILE_SECRET` | off | human check on browser create |
| `DEADDROP_LOG_IDS` | `truncate` | `full` logs whole secret ids — leave it alone unless you're debugging |

HTTP endpoints: `GET /` (create UI), `GET /s/{id}` (reveal), `GET /about`, `POST /api/v1/secrets`, `GET /api/v1/secrets/{id}`, `GET /api/v1/stats`, plus `/healthz`, `/startupz`, `/readyz`.

## Library

Same SEAL v1 code the CLI and WASM use:

```go
import "github.com/donkeyx/dead-drop/blob"

key, _ := blob.GenerateMasterKey()
pkg, err := blob.Seal([]byte("my secret"), key, blob.SealOptions{
    ContentType: "text/plain; charset=utf-8",
    // Passphrase: []byte("optional second factor"),
})
res, err := blob.Open(pkg, key, nil)
```

Golden vectors: `blob/testdata/v1_nopass.json`, `v1_passphrase.json`.

## Develop

```bash
go test ./...
make build
make wasm        # web/static/dead-drop.wasm + wasm_exec.js
make wasm-test   # Node harness opens the golden vectors
```

CI runs format, tests, race, vet, `govulncheck`, WASM size (gzip ≤ 1.5 MiB, currently ~1.0), and Playwright (text drop, file drop, burn, no fragment on the wire). Locally: `npm ci && npx playwright install --with-deps chromium && npm run test:browser`.

## License

MIT — see [LICENSE](LICENSE).
