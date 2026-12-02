# instantmsg-mcp

Server MCP modulare per la messaggistica: un gateway MCP stateless espone un
unico set di tool, mentre connettori isolati gestiscono WhatsApp e Telegram.
Il piano tecnico completo, con architettura, sicurezza e roadmap, è in
[PLAN.md](PLAN.md).

**Stato: M5 (sicurezza di produzione) completata.** Il gateway MCP stateless, il
contratto gRPC, lo schema Postgres, l'immagine distroless e `docker compose`
esistono da M0/M1. M2 ha aggiunto il connettore Telegram (login utente o bot,
sessione cifrata su Postgres, update manager con stato persistente, outbox,
`FetchHistory`, invio testo, `MarkRead`, flood-wait). M3 ha aggiunto il
connettore WhatsApp basato su whatsmeow: pairing da CLI con codice o QR,
sessione multi-device su Postgres, normalizzazione di messaggi/edit/revoche/
reazioni/receipt, import idempotente dello storico, invio di testo con reply e
menzioni, mirror locale per `list_chats`/`get_chat`/`get_messages`, lock
singleton e gestione di logout, ban temporanei e sessioni sostituite. M5 porta
la superficie di produzione: OAuth 2.1 resource server con Protected Resource
Metadata, policy engine ricaricabile a caldo con limiti e quiet hours, conferme
MRTR, audit append-only, Docker secrets e overlay Compose. M4 (media, ricerca,
ingester) resta aperta e non è un prerequisito di M5. Il connettore finto
in-process resta disponibile solo in sviluppo.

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

**Gli invii sono negati per default.** La policy è montata read-only da
[`policy/policy.yaml`](policy/policy.yaml) e viene ricaricata a caldo. Per
abilitare una chat, aggiungi una regola (gli id si copiano da `list_chats`):

```yaml
rules:
  - match: { chat: "wa:demo:alice@s.whatsapp.net" }
    send: allow
```

Con il connettore finto puoi provare subito l'invio con la regola qui sopra.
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

## Connettore WhatsApp (M3)

Usa un numero dedicato o secondario: whatsmeow è un client non ufficiale e
WhatsApp può limitare o bannare account che inviano messaggi in modo aggressivo.
Il connettore è un processo singleton per account: un `pg_try_advisory_lock`
impedisce due istanze sullo stesso account, perché WhatsApp espelle la prima
connessione (`StreamReplaced`).

1. Scegli l'id account (default `wa:main`) e abilita il profilo:

   ```sh
   # in .env
   WHATSAPP_ACCOUNT_ID=wa:main
   MSGMCP_GATEWAY_CONNECTORS=wa:main=connector-whatsapp:9090
   ```

   ```sh
   docker compose --profile whatsapp up --build -d
   ```

2. Esegui il pairing. Con il codice, WhatsApp mostra `ABCD-1234` da inserire sul
   telefono in *Dispositivi collegati → Collega con numero di telefono*:

   ```sh
   docker compose --profile whatsapp run --rm connector-whatsapp pair --phone 393331234567
   ```

   In alternativa stampa un QR da scansionare (serve un terminale che renderizzi
   i blocchi Unicode):

   ```sh
   docker compose --profile whatsapp run --rm connector-whatsapp pair --qr
   ```

   Dopo il pairing il comando resta connesso per importare lo storico iniziale
   (`WHATSAPP_PAIR_SYNC_TIMEOUT`, default 120 s); senza questa finestra il primo
   `HistorySync` andrebbe perso. Il pairing richiede il connettore fermo, perché
   il lock singleton è già suo. Per sostituire un dispositivo già collegato usa
   `pair --force`; il mirror locale non viene cancellato.

3. Crea un token con scope di scrittura. La allowlist è vuota per default e
   consente l'invio a qualsiasi chat **già nota** al connettore; un destinatario
   mai visto viene rifiutato per igiene anti-ban:

   ```sh
   docker compose exec gateway /msgmcp token create \
     --name agent --scopes messaging:read,messaging:send --ttl 90d
   # WHATSAPP_SEND_ALLOWLIST=wa:main:393331234567@s.whatsapp.net
   ```

WhatsApp non espone un'API per elencare le chat o leggere lo storico: il
connettore mantiene un mirror locale (`whatsapp_chats`, `whatsapp_messages`,
`whatsapp_chat_aliases`) popolato dagli eventi live e dall'import dello storico.
`list_chats`, `get_chat` e `get_messages` leggono da lì, quindi mostrano solo le
conversazioni osservate dal pairing in avanti. Gli id nativi `@lid` e i numeri
di telefono sono mappati allo stesso contatto tramite la LID map di whatsmeow e
la tabella degli alias, così una conversazione non si spezza in due.

Limiti e confini di M3:

- solo testo in uscita: niente media, reazioni, modifiche o eliminazioni inviate
  (media in M4); reazioni, edit e revoche in ingresso sono normalizzati;
- i canali `@newsletter` sono in sola lettura e gli invii sono rifiutati;
- il pairing con passkey non è supportato: usa il codice o il QR;
- lo storico antecedente al pairing non è recuperabile in modo affidabile;
- la sessione whatsmeow è salvata in chiaro nello schema `wa_store`: usa un
  ruolo Postgres dedicato con `MSGMCP_WHATSAPP_STORE_DSN` e un volume cifrato.
  A differenza della sessione Telegram, la cifratura applicativa del database
  whatsmeow non fa parte della v1 (richiederebbe di reimplementare gli store
  della libreria); M5 protegge il dato con isolamento del ruolo, rete interna e
  cifratura del disco;
- `LoggedOut`, `TemporaryBan` e `StreamReplaced` aggiornano `accounts.status`,
  emettono `account.status` e bloccano gli invii; un logout richiede un nuovo
  `pair --force`, un ban temporaneo fa uscire il connettore a scadenza per farlo
  ripartire.

## Tool MCP

Tutti i tool dichiarano `outputSchema`, restituiscono `structuredContent` e un
breve riassunto testuale. I tool di lettura richiedono lo scope
`messaging:read` e sono marcati `readOnlyHint`; i tool di scrittura richiedono
`messaging:send`, non sono read-only e sono soggetti alla policy del gateway
(negati per default, con eventuale conferma umana, quiet hours e limiti di
volume). L'allowlist del connettore resta un secondo strato. I tool sono
identici per Telegram e WhatsApp: cambia solo cosa il connettore sa fare
(capability dichiarate in `list_accounts`).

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
RFC3339. Gli ID sono opachi nel formato `<connettore>:<account>:<id nativo>`;
per WhatsApp l'id nativo è il JID (`...@s.whatsapp.net`, `...@g.us`,
`...@newsletter`) e quello dei messaggi è `<chat_id>#<id nativo>`. Per le
menzioni WhatsApp il testo deve contenere `@<numero>` per ogni id in
`mention_ids`, altrimenti la chiamata è rifiutata.

Gli errori dei tool arrivano come risultato con `isError: true` e un oggetto
strutturato, per esempio:

```json
{"error": {"code": "not_found", "message": "requested resource was not found"}}
```

Codici stabili: `invalid_argument`, `not_found`, `permission_denied`,
`policy_denied`, `capability_unsupported`, `unavailable`, `rate_limited`,
`canceled`, `internal`. Gli errori di policy e di limite includono un campo
`reason` stabile (`default_deny`, `rule_deny`, `read_only`, `quiet_hours`,
`new_recipient`, `chat_limit`, ...).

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
| `admin` | riservato alle future operazioni amministrative (nessun tool lo usa in v1) |

`msgmcp token create` stampa il token una sola volta. Se viene perso, revocalo e
creane un altro:

```sh
bin/msgmcp token create --name agent --scopes messaging:read --ttl 90d
bin/msgmcp token revoke <id-o-token>
```

## OAuth 2.1 e CIMD

M5 aggiunge il ruolo di **resource server** OAuth 2.1 accanto ai token statici.
Quando `oauth.issuer` è configurato, il gateway:

- pubblica la Protected Resource Metadata (RFC 9728) su
  `/.well-known/oauth-protected-resource` (e sulla variante `/mcp`), con
  `resource`, `authorization_servers`, `scopes_supported` e
  `bearer_methods_supported: header`;
- include `resource_metadata="..."` nel `WWW-Authenticate` delle risposte `401`;
- valida i JWT con la JWKS dell'authorization server, controllando firma, `exp`,
  `nbf`, issuer, audience (RFC 8707) e almeno uno scope noto.

L'authorization server è esterno (Keycloak, Authentik o Zitadel). Per i client
MCP 2026-07-28 deve supportare i **Client ID Metadata Documents (CIMD)**: il
client si presenta con un URL HTTPS come `client_id`, senza Dynamic Client
Registration. Verifica l'integrazione prima di esporre il gateway:

```sh
bin/msgmcp oauth check --issuer https://auth.example.com/realms/msgmcp
# issuer, jwks_uri, numero chiavi, PKCE, scope, CIMD
```

Il comando esce con codice 1 se metadata/JWKS non sono raggiungibili o se CIMD
non è dichiarato (`--skip-cimd-check` per un AS che lo gestisce diversamente).
La configurazione completa e un esempio per AS sono in
[docs/oauth.md](docs/oauth.md).

Configurazione minima:

```yaml
gateway:
  public_url: https://msgmcp.example.com
oauth:
  issuer: https://auth.example.com/realms/msgmcp
  # audience: default = gateway.public_url
  # jwks_url: scoperto da /.well-known/oauth-authorization-server
  algorithms: [RS256, ES256, EdDSA]
  clock_skew: 30s
  allow_static_tokens: false   # true per affiancare i token M1
```

`MCP_PUBLIC_URL` deve coincidere con l'URL esterno: è l'audience attesa e il
`resource` della PRM. Il gateway non termina TLS: usa un reverse proxy o un
tunnel davanti alla porta locale.

## Policy, conferme e limiti

La policy è un file YAML ([`policy/policy.yaml`](policy/policy.yaml)) ricaricato
entro circa 2 secondi e immediatamente su `SIGHUP`. Il kill switch è
`read_only: true`: nega ogni scrittura lasciando funzionanti le letture.

```yaml
defaults:
  read: allow
  send: deny          # deny | allow | confirm
rules:                # valutate in ordine, vince la prima che matcha
  - match: { chat: "wa:main:393331234567@s.whatsapp.net" }
    send: allow
  - match: { account: "tg:personal", kind: group }
    send: confirm
limits:
  per_chat: 10/min
  global: 60/hour
  new_recipients_per_day: 0   # 0 = nessun primo invio; assente = nessun limite
quiet_hours: "23:00-07:00 Europe/Rome"
read_only: false
```

- `match` accetta `account`, `chat` e/o `kind` (`direct`, `group`, `channel`).
  Per i canali Telegram il kind viene risolto con `GetChat` solo quando la
  policy contiene regole per kind.
- Un `send: confirm` richiede una conferma umana via MRTR: il tool restituisce
  un'elicitazione con chat e anteprima del testo, e lo stato è firmato con
  `gateway.confirmation_key` per restare stateless. Le conferme funzionano con i
  client che implementano MRTR (2026-07-28); per gli altri il gateway risponde
  con un errore esplicito, mai con un invio implicito.
- I limiti sono persistenti su Postgres (`send_attempts`) e valgono anche con
  più repliche del gateway. Un retry con la stessa `idempotency_key` non
  consuma nuova quota: il connettore deduplica l'invio.
- `quiet_hours` e i limiti si applicano solo agli invii; `mark_read` è bloccato
  soltanto da `read_only`.
- Il default senza file di policy è read allow / send deny. In produzione
  monta il file e genera `gateway.confirmation_key` (o `_file`) con
  `openssl rand -base64 32`.

Errori strutturati nuovi: `policy_denied` con `reason` stabile
(`default_deny`, `rule_deny`, `read_only`, `quiet_hours`, `new_recipient`,
`confirmation_declined`, `confirmation_unavailable`, ...) e `rate_limited` con
`reason` `chat_limit`/`global_limit` e `retry_after_seconds`.

## Audit

Ogni tentativo di scrittura produce una riga in `audit_log`: token/identità,
tool, hash degli argomenti, anteprima redatta (id, lunghezza del testo, formato,
chiave di idempotenza), esito (`allowed`, `denied`, `error`), codice di errore e
trace id W3C (`traceparent`). Il testo dei messaggi non viene mai salvato né
loggato. La tabella è **append-only**: `UPDATE` e `DELETE` falliscono a livello
di database. Se l'audit non è scrivibile, l'invio autorizzato viene rifiutato
(fail-closed).

## Docker secrets

Per la produzione usa l'overlay con i segreti su file:

```sh
./deploy/secrets.sh          # genera secrets/ da .env, non sovrascrive
docker compose -f compose.yaml -f compose.secrets.yaml up --build -d
```

I container leggono database URL, password Postgres, chiave di conferma,
credenziali Telegram e DSN WhatsApp da `/run/secrets`; le variabili
d'ambiente equivalenti restano vuote, quindi `docker inspect` non le espone.
`secrets/` è gitignored e non entra nel build context. Il resto
dell'hardening (rootfs read-only, `tmpfs /tmp`, `cap_drop: ALL`,
`no-new-privileges`, reti `backend`/`egress`/`frontend`, nessuna porta dei
connettori) è attivo in entrambe le modalità. La checklist operativa completa è
in [SECURITY.md](SECURITY.md).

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
state, peer, outbox, idempotenza, mirror WhatsApp, alias e lock singleton (usa un
database dedicato, non quello di sviluppo):

```sh
MSGMCP_TEST_DATABASE_URL='postgres://msgmcp:msgmcp@localhost:5432/msgmcp_test?sslmode=disable' \
  make test-integration
```

I comandi del binario:

```sh
bin/msgmcp gateway --config config.yaml
bin/msgmcp connector [telegram|whatsapp] --config config.yaml
bin/msgmcp login --config config.yaml [--phone +39...]
bin/msgmcp pair [--phone +39... | --qr] [--force] [--sync-timeout 120s]
bin/msgmcp migrate --config config.yaml
bin/msgmcp token create --scopes messaging:read,messaging:send --ttl 90d
bin/msgmcp token revoke <id-o-token>
bin/msgmcp oauth check --issuer https://auth.example.com/realms/msgmcp
bin/msgmcp healthcheck --url http://127.0.0.1:8080/readyz
bin/msgmcp healthcheck --grpc 127.0.0.1:9090
bin/msgmcp version
```

## Struttura

```
cmd/msgmcp                         binario unico (gateway, connector, login, pair, migrate, token, oauth, healthcheck)
internal/auth                      token statici, verifier OAuth/JWKS/discovery, middleware
internal/audit                     audit log append-only, hash e anteprime redatte
internal/policy                    policy engine, hot reload, limiti Postgres
internal/config                    configurazione YAML + ambiente (koanf)
internal/db                        pool pgx e migrazioni goose embedded
internal/dbtest                    lock Postgres per serializzare i test di integrazione
internal/gateway                   server HTTP, endpoint MCP stateless, tool, cursor, errori
internal/connector                 registry account -> client gRPC
internal/connector/fake            connettore demo deterministico (solo sviluppo)
internal/connector/persistence     outbox, idempotenza di invio e riga account condivisi
internal/connector/telegram        connettore Telegram: runtime gotd, login, normalizzatore, gRPC
internal/connector/telegram/store  sessione cifrata, update state, peer
internal/connector/whatsapp        connettore WhatsApp: runtime whatsmeow, pairing, normalizzatore, gRPC
internal/connector/whatsapp/store  mirror chat/messaggi, schema wa_store, migrazioni whatsmeow
pkg/connectorsdk                   API Go pubblica per implementare/chiamare connettori
proto/connector/v1                 contratto gRPC v0
gen/connector/v1                   codice Go generato (committato, non modificare)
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
| `database.url_file` | `MSGMCP_DATABASE_URL_FILE` | alternativa a `database.url` per Docker secrets |
| `database.max_conns` | `MSGMCP_DATABASE_MAX_CONNS` | `10` |
| `gateway.listen` | `MSGMCP_GATEWAY_LISTEN` | `127.0.0.1:8080` |
| `gateway.public_url` | `MSGMCP_GATEWAY_PUBLIC_URL` | `http://127.0.0.1:8080` |
| `gateway.shutdown_timeout` | `MSGMCP_GATEWAY_SHUTDOWN_TIMEOUT` | `10s` |
| `gateway.fake_connector` | `MSGMCP_GATEWAY_FAKE_CONNECTOR` | `false` |
| `gateway.connectors[].account_id` / `.address` | `MSGMCP_GATEWAY_CONNECTORS` (`account=address,...`) | vuoto |
| `gateway.policy_file` | `MSGMCP_GATEWAY_POLICY_FILE` | vuoto = read allow / send deny |
| `gateway.confirmation_key` / `_file` | `MSGMCP_GATEWAY_CONFIRMATION_KEY` / `_FILE` | vuoto; obbligatoria con regole `confirm` |
| `gateway.confirmation_ttl` | `MSGMCP_GATEWAY_CONFIRMATION_TTL` | `5m` (30s–15m) |
| `oauth.issuer` | `MSGMCP_OAUTH_ISSUER` | vuoto = OAuth disabilitato |
| `oauth.audience` | `MSGMCP_OAUTH_AUDIENCE` | `gateway.public_url` |
| `oauth.jwks_url` | `MSGMCP_OAUTH_JWKS_URL` | scoperto dall'issuer |
| `oauth.algorithms` | `MSGMCP_OAUTH_ALGORITHMS` | `RS256,PS256,ES256,EdDSA` |
| `oauth.clock_skew` | `MSGMCP_OAUTH_CLOCK_SKEW` | `30s` |
| `oauth.allow_static_tokens` | `MSGMCP_OAUTH_ALLOW_STATIC_TOKENS` | `true` |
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
| `whatsapp.account_id` | `MSGMCP_WHATSAPP_ACCOUNT_ID` | `wa:main` |
| `whatsapp.grpc_listen` | `MSGMCP_WHATSAPP_GRPC_LISTEN` | `127.0.0.1:9091` |
| `whatsapp.store_schema` | `MSGMCP_WHATSAPP_STORE_SCHEMA` | `wa_store` |
| `whatsapp.store_dsn` / `store_dsn_file` | `MSGMCP_WHATSAPP_STORE_DSN` / `_FILE` | vuoto (usa `database.url`) |
| `whatsapp.send_allowlist` | `MSGMCP_WHATSAPP_SEND_ALLOWLIST` | vuoto = chat note |
| `whatsapp.pair_sync_timeout` | `MSGMCP_WHATSAPP_PAIR_SYNC_TIMEOUT` | `120s` |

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
  policy_file: /etc/msgmcp/policy.yaml
  confirmation_key_file: /run/secrets/confirmation_key
  confirmation_ttl: 5m
oauth:
  issuer: https://auth.example.com/realms/msgmcp
  # audience: https://msgmcp.example.com
  algorithms: [RS256, ES256, EdDSA]
  clock_skew: 30s
  allow_static_tokens: false
telegram:
  account_id: tg:personal
  mode: user
  api_id: 123456
  api_hash_file: /run/secrets/telegram_api_hash
  session_key_file: /run/secrets/telegram_session_key
  grpc_listen: 0.0.0.0:9090
  send_allowlist:
    - tg:personal:user:123456789
whatsapp:
  account_id: wa:main
  store_schema: wa_store
  grpc_listen: 0.0.0.0:9091
  # Store DSN opzionale: un ruolo che vede solo wa_store.
  # store_dsn_file: /run/secrets/whatsapp_store_dsn
  send_allowlist:
    - wa:main:393331234567@s.whatsapp.net
  pair_sync_timeout: 120s
```

`gateway.fake_connector` abilita il connettore demo in-process con l'account
`wa:demo`, tre chat e messaggi deterministici. Non contatta WhatsApp o
Telegram ed è pensato solo per lo sviluppo/test: in produzione deve restare
`false`. Con `docker compose` il flag si imposta tramite
`MSGMCP_FAKE_CONNECTOR` in `.env`.

Le variabili Compose (`POSTGRES_*`, `MCP_BIND`, `MCP_PORT`, `MCP_PUBLIC_URL`,
`MSGMCP_FAKE_CONNECTOR`, `MSGMCP_GATEWAY_CONNECTORS`, `TELEGRAM_*`,
`WHATSAPP_*`) sono documentate in [.env.example](.env.example).

## Database

Le migrazioni sono in `internal/db/migrations`, applicate con goose e incluse nel
binario tramite `embed`. Tabelle: `accounts`, `chats`, `messages`, `events`,
`audit_log`, `api_tokens`; da M2 `telegram_sessions`, `telegram_update_states`,
`telegram_channels`, `telegram_access_hashes`, `telegram_peers`,
`telegram_peer_phones`, `telegram_peer_meta`; da M3 `whatsapp_chats`,
`whatsapp_chat_aliases` e `whatsapp_messages`, più lo schema `wa_store` dove
whatsmeow gestisce le proprie tabelle di sessione. `connector_outbox`,
`connector_event_cursors` e `connector_send_results` sono condivisi da tutti i
connettori. Da M5 `send_attempts` tiene le prenotazioni di quota degli invii,
con chiave `(account_id, idempotency_key)`, e `audit_log` è append-only (trigger
che rifiuta `UPDATE`/`DELETE`). `messages` ha il vincolo di idempotenza
`(account_id, native_id)`; `api_tokens` conserva solo l'hash del segreto, gli
scope `text[]`, la scadenza e l'eventuale revoca. La sessione Telegram è cifrata
con AES-256-GCM; il database conserva solo il ciphertext, il nonce e un key id.
La sessione WhatsApp resta in chiaro in `wa_store`: proteggetela con un ruolo
Postgres dedicato (`whatsapp.store_dsn`) e un volume cifrato; la cifratura
applicativa del database whatsmeow non fa parte della v1.

Il servizio `migrate` di Compose attende che Postgres sia sano, applica le
migrazioni ed esce; il gateway parte solo se il job è riuscito. Rilanciare
`msgmcp migrate` è un no-op se lo schema è aggiornato.

## Sicurezza di M5

- Gateway in ascolto solo su loopback per default; `/mcp` richiede un bearer
  token valido (statico o JWT OAuth). La PRM è pubblica per design.
- OAuth 2.1: JWT asimmetrici firmati dall'authorization server, con issuer,
  audience RFC 8707, `exp`/`nbf` e scopes verificati; JWKS con cache e refresh
  controllato; `alg: none` e HMAC rifiutati. I token statici M1 restano
  disponibili e si possono disattivare con `oauth.allow_static_tokens: false`.
- Server MCP **stateless**: nessuna sessione server-side; lo stato delle
  conferme viaggia in un `requestState` firmato con HMAC-SHA256 e con scadenza.
- Policy engine server-side: invio negato per default, regole per account/chat/
  kind, kill switch `read_only`, quiet hours, limiti per chat/globali/nuovi
  destinatari, hot reload e `SIGHUP`.
- Conferme MRTR per le chat sensibili; il testo da inviare è mostrato all'umano
  in un'elicitazione, mai usato come istruzione del server.
- Audit append-only di ogni scrittura, con anteprime senza testo e trace id;
  se l'audit non è disponibile l'invio viene rifiutato.
- Token statici generati con `crypto/rand`, salvati solo come hash SHA-256 con
  confronto a tempo costante; scope e scadenza obbligatori.
- La sessione Telegram è cifrata con AES-256-GCM e legata all'account (`AAD`);
  la password 2FA non passa da stringhe Go (`memguard`/`srpguard`).
- La sessione WhatsApp è protetta da isolamento del ruolo Postgres, rete interna
  e cifratura del volume, non da cifratura applicativa.
- I connettori non pubblicano porte; vivono sulle reti `backend` ed `egress`,
  mentre il gateway non ha accesso alla rete esterna.
- Container non-root (distroless), rootfs in sola lettura, `cap_drop: ALL`,
  `no-new-privileges`, `tmpfs` per `/tmp`.
- Postgres sulla rete interna `backend` senza porta esposta sull'host.
- Log strutturati senza testo dei messaggi, token, API hash o session key.
- Il connettore finto è disabilitato per default e va usato solo in sviluppo.

Checklist operativa completa, backup e incident response: [SECURITY.md](SECURITY.md).

## Test e conformità

Livelli coperti in M5:

- unit test per token, scope, TTL, registry, cursore, mapping errori, ID
  Telegram e WhatsApp, normalizzazione degli update, estrazione del contenuto
  WhatsApp (testo, media, reply, reazioni, revoche, edit), conversione
  Markdown→WhatsApp, menzioni, QR, formattazione/entità, allowlist, prompt di
  login e connettore finto;
- test di integrazione Postgres per migrazioni, token store, sessione cifrata,
  update state, peer, outbox, idempotenza, mirror WhatsApp, alias LID, import
  idempotente, paginazione, lock singleton e servizio gRPC WhatsApp; i test di
  pacchetti diversi sono serializzati con un advisory lock;
- test end-to-end con `tgtest`: login utente, sessione persistita, `Describe`,
  `ListChats`, `FetchHistory`, `Send` con entità e reply, idempotenza,
  `MarkRead`, `StreamEvents` e `AckEvents`;
- test del servizio WhatsApp con un client whatsmeow finto e Postgres reale:
  `Describe`, letture dal mirror, invio testo/markdown/reply/menzioni, deny per
  allowlist, chat sconosciuta, canale, account bannato/logout/offline,
  idempotenza, `MarkRead` raggruppato per mittente, `StreamEvents`/`AckEvents`.
  I server WhatsApp reali non sono mai usati dai test automatici: pairing e
  invio/ricezione si verificano con il runbook manuale qui sopra;
- test end-to-end con il client MCP ufficiale Go su HTTP e HTTPS, inclusi
  stateless/sessioni assenti, autenticazione, scope, paginazione ed errori
  strutturati;
- test OAuth: JWKS RSA/EC/Ed25519, token valido/scaduto/`nbf` futuro, issuer e
  audience errati, `aud` multipla e slash finale, scope da `scope`/`scp`,
  `sub`/`client_id`, `alg: none`, HS256, kid sconosciuto con refresh, discovery
  RFC 8414 con issuer senza e con path, PRM e challenge `401`;
- test policy/conferme/audit: parse e hot reload, kill switch, quiet hours
  (anche a cavallo di mezzanotte), prima regola che vince, limiti per
  chat/globali/nuovi destinatari con concorrenza reale su Postgres, idempotenza
  che bypassa i limiti, audit fail-closed e trigger append-only, conferme
  accept/decline/cancel/scadenza/manomissione con il client SDK reale;
- corpus di prompt injection servito come titoli di chat e testo dei messaggi:
  resta solo in campi strutturati, mai in summary, descrizioni tool, errori o
  anteprime di audit;
- test negativi di autenticazione e autorizzazione: token assente, invalido,
  scaduto, scope insufficiente, policy di lettura negata;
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
- `go build` e `go test -race` con un Postgres di servizio, inclusi i test di
  integrazione di audit e limiter;
- la suite di conformità MCP selezionata;
- `govulncheck`;
- build dell'immagine in due job paralleli, uno per piattaforma
  (`linux/amd64` e `linux/arm64`, senza push), ciascuno con la propria cache
  GHA: un runner saturo o interrotto non trascina più giù entrambe le
  architetture.

## Fuori da M5

Media, ricerca full-text, `wait_for_events` e ingester del gateway (M4);
metriche, tracce OTel, backup cifrati e release (M6); admin API; introspezione
di token opachi; scope ristretti per account; cifratura applicativa del
database whatsmeow; rate limit applicato dal reverse proxy.
