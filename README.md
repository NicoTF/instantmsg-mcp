# instantmsg-mcp

Server MCP modulare per la messaggistica: un gateway MCP stateless espone un
unico set di tool, mentre connettori isolati gestiscono WhatsApp e Telegram.
Il piano tecnico completo, con architettura, sicurezza e roadmap, è in
[PLAN.md](PLAN.md).

**Stato: M2 (connettore Telegram) completata.** Il gateway MCP stateless, il
contratto gRPC, lo schema Postgres, l'immagine distroless e `docker compose`
esistono da M0/M1. M2 aggiunge il connettore Telegram reale: login utente o bot,
sessione cifrata su Postgres, update manager con stato persistente, outbox,
`FetchHistory`, invio testo con entità, `MarkRead`, flood-wait, rate limit e una
allowlist di invio opzionale: vuota consente l'invio a qualsiasi chat, se
configurata limita i destinatari. Il connettore WhatsApp arriva con M3;
il connettore finto in-process resta disponibile solo in sviluppo.

## Requisiti

- Go 1.26.11 (il `go.mod` fissa il toolchain; `go` lo scarica da solo)
- Docker con Compose v2
- (opzionale) un database Postgres per i test di migrazione
- (opzionale) Node.js/npx per la suite di conformità MCP

## Avvio rapido

```sh
cp .env.example .env
# Cambia POSTGRES_PASSWORD in .env prima di esporre il servizio.
# .env.example abilita MSGMCP_FAKE_CONNECTOR=true per la demo in sviluppo.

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

## Connettore Telegram (M2)

Il connettore è un processo separato, singleton per account. Il gateway gli
parla solo via gRPC sulla rete interna; nessuna porta del connettore è
pubblicata.

1. Crea un'applicazione su [my.telegram.org](https://my.telegram.org) e copia
   `api_id` e `api_hash` in `.env` (`TELEGRAM_API_ID`, `TELEGRAM_API_HASH`).
2. Genera la chiave che cifra la sessione:

   ```sh
   openssl rand -base64 32
   ```

   Mettila in `TELEGRAM_SESSION_KEY` e conservala insieme al backup del
   database: senza di essa la sessione non è decifrabile.
3. Avvia lo stack con il profilo Telegram e collega il gateway al connettore:

   ```sh
   MSGMCP_GATEWAY_CONNECTORS=tg:personal=connector-telegram:9090 \
     docker compose --profile telegram up --build -d
   ```

4. Esegui il login interattivo (codice e, se presente, password 2FA). La
   password 2FA viene letta senza echo e gestita con `memguard`/`srpguard`:

   ```sh
   docker compose --profile telegram run --rm -it connector-telegram login
   ```

5. Crea un token con lo scope di scrittura. L'allowlist di invio è vuota per
   default, quindi il connettore può inviare a qualsiasi chat; impostala con gli
   id delle chat ammesse per limitare i destinatari:

   ```sh
   docker compose exec gateway /msgmcp token create \
     --name agent --scopes messaging:read,messaging:send --ttl 90d
   # TELEGRAM_SEND_ALLOWLIST=tg:personal:user:123456789
   ```

Per la modalità bot imposta `TELEGRAM_MODE=bot` e `TELEGRAM_BOT_TOKEN`; in
modalità bot `history_fetch` è disabilitato e `get_messages` risponde
`capability_unsupported`. Il comando `login` convalida il token del bot.

Limiti e confini di M2:

- solo testo (niente media, reazioni, modifiche o eliminazioni);
- `mention_ids` non è ancora supportato: le menzioni Markdown
  `tg://user?id=...` funzionano come entità normali;
- le chat archiviate non compaiono in `list_chats`;
- `StreamEvents`/`AckEvents` sono implementati nel connettore; l'ingester del
  gateway e `wait_for_events` arrivano con M4;
- una sessione Telegram vale come accesso completo all'account: proteggi
  database, `TELEGRAM_SESSION_KEY` e backup.

## Tool MCP di M2

Tutti i tool dichiarano `outputSchema`, restituiscono `structuredContent` e un
breve riassunto testuale. I tool di lettura richiedono lo scope
`messaging:read` e sono marcati `readOnlyHint`; i tool di scrittura richiedono
`messaging:send`, non sono read-only e restano soggetti all'allowlist del
connettore, quando questa è configurata.

| Tool | Tipo | Argomenti | Risultato |
| --- | --- | --- | --- |
| `list_accounts` | lettura | nessuno | account configurati, stato e capability |
| `list_chats` | lettura | `account_id` obbligatorio; `query`, `kind`, `unread_only`, `limit` (1–100, default 50), `cursor` | chat, `next_cursor` |
| `get_chat` | lettura | `chat_id` obbligatorio | dettagli della chat e partecipanti |
| `get_messages` | lettura | `chat_id` obbligatorio; `limit`, `cursor`, `before`, `after` | messaggi, `next_cursor` |
| `send_message` | scrittura | `chat_id`, `text` obbligatori; `format` (`plain`/`markdown`, default markdown), `reply_to_id`, `idempotency_key` | `message_id`, `timestamp` |
| `mark_read` | scrittura | `chat_id` obbligatorio; `up_to_message_id` | `acknowledged_at` |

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
| `messaging:read` | tutti i tool di lettura |
| `messaging:send` | `send_message`, `mark_read` |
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

Test di integrazione di migrazioni, token store, sessione Telegram, update
state, peer, outbox e idempotenza (usa un database dedicato, non quello di
sviluppo):

```sh
MSGMCP_TEST_DATABASE_URL='postgres://msgmcp:msgmcp@localhost:5432/msgmcp_test?sslmode=disable' \
  make test-integration
```

I comandi del binario:

```sh
bin/msgmcp gateway --config config.yaml
bin/msgmcp connector --config config.yaml
bin/msgmcp login --config config.yaml [--phone +39...]
bin/msgmcp migrate --config config.yaml
bin/msgmcp token create --scopes messaging:read,messaging:send --ttl 90d
bin/msgmcp token revoke <id-o-token>
bin/msgmcp healthcheck --url http://127.0.0.1:8080/readyz
bin/msgmcp healthcheck --grpc 127.0.0.1:9090
bin/msgmcp version
```

## Struttura

```
cmd/msgmcp                 binario unico (gateway, connector, login, migrate, token, healthcheck)
internal/auth              token statici: generazione, hash, store, middleware
internal/config            configurazione YAML + ambiente (koanf)
internal/db                pool pgx e migrazioni goose embedded
internal/dbtest            lock Postgres per serializzare i test di integrazione
internal/gateway           server HTTP, endpoint MCP stateless, tool, cursor, errori
internal/connector         registry account -> client gRPC
internal/connector/fake    connettore demo deterministico (solo sviluppo)
internal/connector/telegram connettore Telegram: runtime gotd, login, normalizzatore, gRPC
internal/connector/telegram/store sessione cifrata, update state, peer, outbox, idempotenza
internal/connector/whatsapp documentazione del futuro connettore WhatsApp (M3)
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

M2 aggiunge, sempre in modo additivo:

- `TextContent.formatting` per distinguere testo semplice e Markdown;
- `Receipt.up_to_message_id` per i receipt Telegram, che riportano un
  high-water mark invece di una lista di messaggi.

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
| `gateway.connectors[].account_id` / `.address` | `MSGMCP_GATEWAY_CONNECTORS` (`account=address,...`) | vuoto |
| `telegram.account_id` | `MSGMCP_TELEGRAM_ACCOUNT_ID` | `tg:personal` |
| `telegram.mode` | `MSGMCP_TELEGRAM_MODE` | `user` |
| `telegram.api_id` | `MSGMCP_TELEGRAM_API_ID` | obbligatoria per il connettore |
| `telegram.api_hash` / `api_hash_file` | `MSGMCP_TELEGRAM_API_HASH` / `_FILE` | obbligatoria |
| `telegram.phone` | `MSGMCP_TELEGRAM_PHONE` | vuoto (login interattivo) |
| `telegram.bot_token` / `bot_token_file` | `MSGMCP_TELEGRAM_BOT_TOKEN` / `_FILE` | solo bot |
| `telegram.session_key` / `session_key_file` | `MSGMCP_TELEGRAM_SESSION_KEY` / `_FILE` | obbligatoria, 32 byte |
| `telegram.grpc_listen` | `MSGMCP_TELEGRAM_GRPC_LISTEN` | `127.0.0.1:9090` |
| `telegram.send_allowlist` | `MSGMCP_TELEGRAM_SEND_ALLOWLIST` | vuoto = consente tutti |
| `telegram.max_flood_wait` | `MSGMCP_TELEGRAM_MAX_FLOOD_WAIT` | `30s` |
| `telegram.rate_limit_per_second` | `MSGMCP_TELEGRAM_RATE_LIMIT_PER_SECOND` | `20` |
| `telegram.rate_limit_burst` | `MSGMCP_TELEGRAM_RATE_LIMIT_BURST` | `20` |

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
  fake_connector: false
  connectors:
    - account_id: tg:personal
      address: connector-telegram:9090
telegram:
  account_id: tg:personal
  mode: user
  api_id: 123456
  api_hash_file: /run/secrets/telegram_api_hash
  session_key_file: /run/secrets/telegram_session_key
  grpc_listen: 0.0.0.0:9090
  send_allowlist:
    - tg:personal:user:123456789
```

`gateway.fake_connector` abilita il connettore demo in-process con l'account
`wa:demo`, tre chat e messaggi deterministici. Non contatta WhatsApp o
Telegram ed è pensato solo per lo sviluppo/test: in produzione deve restare
`false`. Con `docker compose` il flag si imposta tramite
`MSGMCP_FAKE_CONNECTOR` in `.env`.

Le variabili Compose (`POSTGRES_*`, `MCP_BIND`, `MCP_PORT`, `MCP_PUBLIC_URL`,
`MSGMCP_FAKE_CONNECTOR`, `MSGMCP_GATEWAY_CONNECTORS`, `TELEGRAM_*`) sono
documentate in [.env.example](.env.example).

## Database

Le migrazioni sono in `internal/db/migrations`, applicate con goose e incluse nel
binario tramite `embed`. Tabelle: `accounts`, `chats`, `messages`, `events`,
`audit_log`, `api_tokens` e, da M2, `telegram_sessions`,
`telegram_update_states`, `telegram_channels`, `telegram_access_hashes`,
`telegram_peers`, `telegram_peer_phones`, `telegram_peer_meta`,
`connector_outbox`, `connector_event_cursors` e `connector_send_results`.
`messages` ha il vincolo di idempotenza `(account_id, native_id)`; `api_tokens`
conserva solo l'hash del segreto, gli scope `text[]`, la scadenza e l'eventuale
revoca. La sessione Telegram è cifrata con AES-256-GCM; il database conserva
solo il ciphertext, il nonce e un key id.

Il servizio `migrate` di Compose attende che Postgres sia sano, applica le
migrazioni ed esce; il gateway parte solo se il job è riuscito. Rilanciare
`msgmcp migrate` è un no-op se lo schema è aggiornato.

## Sicurezza di M2

- Gateway in ascolto solo su loopback per default; `/mcp` richiede un bearer
  token valido.
- Token generati con `crypto/rand`, salvati solo come hash SHA-256 con confronto
  a tempo costante; scope e scadenza obbligatori.
- `send_message` e `mark_read` richiedono lo scope `messaging:send`; il
  connettore nega ogni invio fuori dall'allowlist quando questa è configurata,
  mentre un'allowlist vuota consente l'invio a qualsiasi chat. In produzione va
  quindi impostata esplicitamente. Policy engine completa, conferme MRTR e
  audit restano in M5.
- La sessione Telegram è cifrata con AES-256-GCM e legata all'account
  (`AAD`); una chiave errata viene rilevata senza sovrascrivere la sessione.
  La password 2FA non passa da stringhe Go: è gestita con `memguard` e
  `srpguard`.
- Il connettore Telegram non pubblica porte; vive sulle reti `backend` ed
  `egress`, mentre il gateway non ha accesso alla rete esterna.
- Container non-root (distroless), rootfs in sola lettura, `cap_drop: ALL`,
  `no-new-privileges`.
- Postgres sulla rete interna `backend` senza porta esposta sull'host.
- Log strutturati senza testo dei messaggi, token, API hash o session key.
- Il connettore finto è disabilitato per default e va usato solo in sviluppo.

OAuth 2.1, policy engine completa, conferme MRTR, audit log, Docker secrets e
cifratura at-rest delle sessioni a livello di infrastruttura arrivano con M5.

## Test e conformità

Livelli coperti in M2:

- unit test per token, scope, TTL, registry, cursore, mapping errori, ID
  Telegram, normalizzazione degli update, formattazione Markdown/entità,
  allowlist, prompt di login e connettore finto;
- test di integrazione Postgres per migrazioni, token store, sessione cifrata,
  update state, peer, outbox e idempotenza; i test di pacchetti diversi sono
  serializzati con un advisory lock;
- test end-to-end con `tgtest`: login utente, sessione persistita, `Describe`,
  `ListChats`, `FetchHistory`, `Send` con entità e reply, idempotenza,
  `MarkRead`, `StreamEvents` e `AckEvents`;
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

## Fuori da M2

Connettore WhatsApp (M3), media/ricerca/eventi e ingester del gateway (M4),
OAuth, policy engine completa, conferme MRTR e audit (M5),
metriche/OTel/backup/release (M6).
