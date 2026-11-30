# instantmsg-mcp

Server MCP modulare per la messaggistica: un gateway MCP stateless espone un
unico set di tool, mentre connettori isolati gestiscono WhatsApp e Telegram.
Il piano tecnico completo, con architettura, sicurezza e roadmap, è in
[PLAN.md](PLAN.md).

**Stato: M0 (fondamenta) completata.** In questa milestone esistono il monorepo
Go, il contratto gRPC v0, lo schema Postgres iniziale, l'immagine distroless,
`docker compose` e la CI. Non esistono ancora l'endpoint MCP, i tool e i
connettori: arrivano con M1–M3.

## Requisiti

- Go 1.26.11 (il `go.mod` fissa il toolchain; `go` lo scarica da solo)
- Docker con Compose v2
- (opzionale) un database Postgres per i test di migrazione

## Avvio rapido

```sh
cp .env.example .env
# Cambia POSTGRES_PASSWORD in .env prima di esporre il servizio.
docker compose up --build -d
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

Lo stack avvia `postgres`, applica le migrazioni con il job `migrate` e poi
avvia `gateway`. Per fermarlo:

```sh
docker compose down        # mantiene il volume pgdata
docker compose down -v     # elimina anche i dati
```

Il gateway è pubblicato di default solo su `127.0.0.1:8080`. Per un test in LAN
imposta `MCP_BIND=0.0.0.0` in `.env`: senza TLS e senza autenticazione (M5)
l'esposizione in rete è sconsigliata.

## Sviluppo

```sh
make build          # bin/msgmcp
make test           # go test ./...
make test-race      # go test -race ./...
make lint           # go vet + controllo gofmt
make proto          # buf format + lint + generate (tool fissati in go.mod)
make proto-check    # verifica drift del codice generato
make proto-breaking BASE=main
make vuln           # govulncheck (versione fissata)
```

Test di integrazione delle migrazioni (usa un database dedicato, non quello di
sviluppo):

```sh
MSGMCP_TEST_DATABASE_URL='postgres://msgmcp:msgmcp@localhost:5432/msgmcp_test?sslmode=disable' \
  make test-integration
```

I comandi del binario:

```sh
bin/msgmcp gateway --config config.yaml
bin/msgmcp migrate --config config.yaml
bin/msgmcp healthcheck --url http://127.0.0.1:8080/readyz
bin/msgmcp version
```

## Struttura

```
cmd/msgmcp                 binario unico (gateway, migrate, healthcheck)
internal/config            configurazione YAML + ambiente (koanf)
internal/db                pool pgx e migrazioni goose embedded
internal/gateway           server HTTP e health/readiness
internal/connector/...     documentazione dei futuri connettori (M2, M3)
pkg/connectorsdk           API Go pubblica per implementare/chiamare connettori
proto/connector/v1         contratto gRPC v0
gen/connector/v1           codice Go generato (committato, non modificare)
```

## Contratto gRPC

`proto/connector/v1` definisce `ConnectorService` con le 8 RPC del piano
(`Describe`, `ListChats`, `FetchHistory`, `Send`, `MarkRead`, `DownloadMedia`,
`StreamEvents`, `AckEvents`). Rispetto alla bozza di PLAN.md ogni RPC ha una
risposta `<Rpc>Response` dedicata e il servizio si chiama `ConnectorService`:
sono requisiti della categoria `STANDARD` di `buf lint` e lasciano spazio per
estendere il contratto senza breaking change.

Le convenzioni di errore (codici gRPC, `google.rpc.ErrorInfo` e `RetryInfo`) sono
documentate nei commenti di `connector.proto`. `SendRequest` richiede una
`idempotency_key` stabile tra i retry.

Il codice generato è committato in `gen/` e verificato in CI. Dopo una modifica
ai `.proto` esegui `make proto` e committa anche `gen/`.

## Configurazione

Precedenza: default < file YAML < variabili d'ambiente (solo valori non vuoti).

| Chiave YAML | Variabile | Default |
| --- | --- | --- |
| `log.level` | `MSGMCP_LOG_LEVEL` | `info` |
| `log.format` | `MSGMCP_LOG_FORMAT` | `json` |
| `database.url` | `MSGMCP_DATABASE_URL` | obbligatoria |
| `database.max_conns` | `MSGMCP_DATABASE_MAX_CONNS` | `10` |
| `gateway.listen` | `MSGMCP_GATEWAY_LISTEN` | `127.0.0.1:8080` |
| `gateway.public_url` | `MSGMCP_GATEWAY_PUBLIC_URL` | `http://127.0.0.1:8080` |
| `gateway.shutdown_timeout` | `MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT` | `10s` |

Esempio:

```yaml
log:
  level: debug
  format: text
database:
  url: postgres://msgmcp:secret@localhost:5432/msgmcp?sslmode=disable
  max_conns: 10
gateway:
  listen: 127.0.0.1:8080
  public_url: http://127.0.0.1:8080
  shutdown_timeout: 10s
```

Le variabili Compose (`POSTGRES_*`, `MCP_BIND`, `MCP_PORT`, `MCP_PUBLIC_URL`)
sono documentate in [.env.example](.env.example).

## Database

Le migrazioni sono in `internal/db/migrations`, applicate con goose e incluse nel
binario tramite `embed`. Tabelle iniziali: `accounts`, `chats`, `messages`,
`events`, `audit_log` (append-only; la revoca di UPDATE/DELETE arriva in M5).
`messages` ha il vincolo di idempotenza `(account_id, native_id)`.

Il servizio `migrate` di Compose attende che Postgres sia sano, applica le
migrazioni ed esce; il gateway parte solo se il job è riuscito. Rilanciare
`msgmcp migrate` è un no-op se lo schema è aggiornato.

## Sicurezza di M0

- Gateway in ascolto solo su loopback per default.
- Container non-root (distroless), rootfs in sola lettura, `cap_drop: ALL`,
  `no-new-privileges`.
- Postgres sulla rete interna `backend` senza porta esposta sull'host.
- Nessun token o segreto nel repository; `.env` è ignorato da git.
- Nessuna autenticazione e nessun endpoint MCP: arrivano con M1/M5.

## CI

`.github/workflows/ci.yml` esegue:

- `buf format`, `buf lint`, `buf breaking` sulle PR e controllo del drift di
  `gen/` + `go mod tidy`;
- `golangci-lint`;
- `go build` e `go test -race` con un Postgres di servizio;
- `govulncheck`;
- build multi-arch `linux/amd64,linux/arm64` dell'immagine (senza push).

## Fuori da M0

Tool MCP e token statici (M1), connettore Telegram (M2), connettore WhatsApp
(M3), media/ricerca/eventi (M4), OAuth, policy engine, audit e cifratura delle
sessioni (M5), metriche/OTel/backup/release (M6).
