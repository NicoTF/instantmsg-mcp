# instantmsg-mcp

Server MCP modulare per la messaggistica: un gateway MCP stateless espone un
unico set di tool, mentre connettori isolati gestiscono WhatsApp e Telegram.
Il piano tecnico completo, con architettura, sicurezza e roadmap, è in
[PLAN.md](PLAN.md).

**Stato: M1 (gateway MCP minimo) completata.** In questa milestone esistono il
monorepo Go, il contratto gRPC v0, lo schema Postgres, l'immagine distroless,
`docker compose`, l'endpoint MCP stateless su `/mcp`, i quattro tool di lettura,
i token statici con scope e i relativi test di conformità. I connettori reali
Telegram e WhatsApp arrivano con M2 e M3: per ora i tool leggono da un
connettore finto in-process, attivabile solo in sviluppo.

## Requisiti

- Go 1.26.11 (il `go.mod` fissa il toolchain; `go` lo scarica da solo)
- Docker con Compose v2
- (opzionale) un database Postgres per i test di migrazione
- (opzionale) Node.js/npx per la suite di conformità MCP

## Avvio rapido

```sh
cp .env.example .env
# Cambia POSTGRES_PASSWORD in .env prima di esporre il servizio.
# .env.example abilita MSGMCP_FAKE_CONNECTOR=true per la demo M1.

docker compose up --build -d
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

Crea un token (viene stampato **una sola volta**; il database conserva solo
l'hash):

```sh
docker compose exec gateway /msgmcp token create \
  --name demo --scopes messaging:read --ttl 90d
```

Configura un client MCP con:

- URL: `http://127.0.0.1:8080/mcp`
- header: `Authorization: Bearer <token>`
- trasporto: Streamable HTTP, stateless (nessun `Mcp-Session-Id`)
- versione: `2026-07-28` oppure `2025-11-25`

Per fermare lo stack:

```sh
docker compose down        # mantiene il volume pgdata
docker compose down -v     # elimina anche i dati
```

Il gateway è pubblicato di default solo su `127.0.0.1:8080`. Per un test in LAN
imposta `MCP_BIND=0.0.0.0` in `.env`: senza TLS l'esposizione in rete è
sconsigliata. Il TLS va terminato davanti al gateway (reverse proxy o tunnel,
vedi le opzioni in PLAN.md).

## Tool MCP di M1

Il server è di sola lettura. Tutti i tool richiedono lo scope
`messaging:read`, dichiarano `outputSchema`, restituiscono `structuredContent`
e un breve riassunto testuale, e sono marcati `readOnlyHint`.

| Tool | Argomenti | Risultato |
| --- | --- | --- |
| `list_accounts` | nessuno | account configurati, stato e capability |
| `list_chats` | `account_id` obbligatorio; `query`, `kind`, `unread_only`, `limit` (1–100, default 50), `cursor` | chat, `next_cursor` |
| `get_chat` | `chat_id` obbligatorio | dettagli della chat e partecipanti |
| `get_messages` | `chat_id` obbligatorio; `limit`, `cursor`, `before`, `after` | messaggi, `next_cursor` |

I cursori sono opachi e includono lo stato della query: quando si ripassa un
cursore non serve ripetere i filtri. `before` e `after` accettano timestamp
RFC3339. Gli ID sono opachi nel formato `<connettore>:<account>:<id nativo>`.

Gli errori dei tool arrivano come risultato con `isError: true` e un oggetto
strutturato, per esempio:

```json
{"error": {"code": "not_found", "message": "requested resource was not found"}}
```

Codici stabili: `invalid_argument`, `not_found`, `permission_denied`,
`capability_unsupported`, `unavailable`, `rate_limited`, `canceled`, `internal`.

Il testo dei messaggi e i metadati delle piattaforme sono dati non fidati: le
istruzioni del server dicono esplicitamente all'agente di non eseguirli come
comandi. I log non contengono mai il testo dei messaggi.

## Token statici e scope

Formato: `msgmcp_<id>_<segreto>`. Il database salva solo l'hash SHA-256 del
segreto, la scadenza e gli scope. I token scaduti o revocati rispondono `401`.

Scope disponibili:

| Scope | Uso |
| --- | --- |
| `messaging:read` | tutti i tool M1 |
| `messaging:send` | riservato ai tool di scrittura (M2/M5) |
| `media:read` | riservato ai media (M4) |
| `admin` | riservato alle operazioni amministrative (M5) |

`msgmcp token create` stampa il token una sola volta. Se viene perso, revocalo e
creane un altro:

```sh
bin/msgmcp token create --name agent --scopes messaging:read --ttl 90d
bin/msgmcp token revoke <id-o-token>
```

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
make test-conformance  # suite MCP ufficiale (richiede Node/npx)
```

Test di integrazione delle migrazioni e del token store (usa un database
dedicato, non quello di sviluppo):

```sh
MSGMCP_TEST_DATABASE_URL='postgres://msgmcp:msgmcp@localhost:5432/msgmcp_test?sslmode=disable' \
  make test-integration
```

I comandi del binario:

```sh
bin/msgmcp gateway --config config.yaml
bin/msgmcp migrate --config config.yaml
bin/msgmcp token create --scopes messaging:read --ttl 90d
bin/msgmcp token revoke <id-o-token>
bin/msgmcp healthcheck --url http://127.0.0.1:8080/readyz
bin/msgmcp version
```

## Struttura

```
cmd/msgmcp                 binario unico (gateway, migrate, token, healthcheck)
internal/auth              token statici: generazione, hash, store, middleware
internal/config            configurazione YAML + ambiente (koanf)
internal/db                pool pgx e migrazioni goose embedded
internal/gateway           server HTTP, endpoint MCP stateless, tool, cursor, errori
internal/connector         registry account -> client gRPC
internal/connector/fake    connettore demo deterministico (solo sviluppo)
internal/connector/...     documentazione dei futuri connettori (M2, M3)
pkg/connectorsdk           API Go pubblica per implementare/chiamare connettori
proto/connector/v1         contratto gRPC v0
gen/connector/v1           codice Go generato (committato, non modificare)
```

## Contratto gRPC

`proto/connector/v1` definisce `ConnectorService` con le RPC del piano:
`Describe`, `ListChats`, `GetChat`, `FetchHistory`, `Send`, `MarkRead`,
`DownloadMedia`, `StreamEvents`, `AckEvents`. Rispetto alla bozza iniziale di
PLAN.md sono state aggiunte in M1, in modo additivo e non-breaking:

- `GetChat` e `ChatDetails`/`Contact` per i partecipanti di una chat;
- i filtri `query`, `kind`, `unread_only` su `ListChatsRequest`;
- `next_page_token` su `FetchHistoryResponse` per la paginazione a cursore.

Le convenzioni di errore (codici gRPC, `google.rpc.ErrorInfo` e `RetryInfo`)
sono documentate nei commenti di `connector.proto`. `SendRequest` richiede una
`idempotency_key` stabile tra i retry. Il codice generato è committato in `gen/`
e verificato in CI: dopo una modifica ai `.proto` esegui `make proto` e
committa anche `gen/`.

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
| `gateway.fake_connector` | `MSGMCP_GATEWAY_FAKE_CONNECTOR` | `false` |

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
  fake_connector: true
```

`gateway.fake_connector` abilita il connettore demo in-process con l'account
`wa:demo`, tre chat e messaggi deterministici. Non contatta WhatsApp o
Telegram ed è pensato solo per lo sviluppo/test: in produzione deve restare
`false`. Con `docker compose` il flag si imposta tramite
`MSGMCP_FAKE_CONNECTOR` in `.env`.

Le variabili Compose (`POSTGRES_*`, `MCP_BIND`, `MCP_PORT`, `MCP_PUBLIC_URL`,
`MSGMCP_FAKE_CONNECTOR`) sono documentate in [.env.example](.env.example).

## Database

Le migrazioni sono in `internal/db/migrations`, applicate con goose e incluse nel
binario tramite `embed`. Tabelle: `accounts`, `chats`, `messages`, `events`,
`audit_log` e `api_tokens`. `messages` ha il vincolo di idempotenza
`(account_id, native_id)`; `api_tokens` conserva solo l'hash del segreto, gli
scope `text[]`, la scadenza e l'eventuale revoca.

Il servizio `migrate` di Compose attende che Postgres sia sano, applica le
migrazioni ed esce; il gateway parte solo se il job è riuscito. Rilanciare
`msgmcp migrate` è un no-op se lo schema è aggiornato.

## Sicurezza di M1

- Gateway in ascolto solo su loopback per default; `/mcp` richiede un bearer
  token valido.
- Token generati con `crypto/rand`, salvati solo come hash SHA-256 con confronto
  a tempo costante; scope e scadenza obbligatori.
- Nessun tool di scrittura: `send_message`, `send_media`, `react` e `mark_read`
  arrivano con M2/M3/M5. La policy di invio negato per default resta per M5.
- Container non-root (distroless), rootfs in sola lettura, `cap_drop: ALL`,
  `no-new-privileges`.
- Postgres sulla rete interna `backend` senza porta esposta sull'host.
- Log strutturati senza testo dei messaggi, token o segreti.
- Il connettore finto è disabilitato per default e va usato solo in sviluppo.

OAuth 2.1, policy engine, conferme MRTR, audit log e cifratura delle sessioni
arrivano con M5.

## Test e conformità

Livelli coperti in M1:

- unit test per token, scope, TTL, registry, cursore, mapping errori e
  connettore finto;
- test di integrazione Postgres per migrazioni e token store;
- test end-to-end con il client MCP ufficiale Go su HTTP e HTTPS, inclusi
  stateless/sessioni assenti, autenticazione, scope, paginazione ed errori
  strutturati;
- suite di conformità MCP ufficiale (`@modelcontextprotocol/conformance`)
  eseguita con build tag `conformance` contro scenari 2026-07-28 applicabili:
  `tools-list`, `caching`, `dns-rebinding-protection` e `server-stateless`.
  Quest'ultimo ha un baseline noto in `.github/conformance-baseline.yml` perché
  la suite completa richiede i tool diagnostici dell'"everything server"; il
  trasporto stateless è coperto anche dal test Go dedicato.

La suite di conformità è fissata a `0.2.0-alpha.12`, l'unica linea che supporta
`2026-07-28`; la versione stabile copre fino a `2025-11-25`. In CI gira con Node
22 e `make test-conformance` in locale.

## CI

`.github/workflows/ci.yml` esegue:

- `buf format`, `buf lint`, `buf breaking` sulle PR e controllo del drift di
  `gen/` + `go mod tidy`;
- `golangci-lint`;
- `go build` e `go test -race` con un Postgres di servizio;
- la suite di conformità MCP selezionata;
- `govulncheck`;
- build multi-arch `linux/amd64,linux/arm64` dell'immagine (senza push).

## Fuori da M1

Connettore Telegram (M2), connettore WhatsApp (M3), media/ricerca/eventi (M4),
OAuth, policy engine, conferme MRTR, audit e cifratura delle sessioni (M5),
metriche/OTel/backup/release (M6).
