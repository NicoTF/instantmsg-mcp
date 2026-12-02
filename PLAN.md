# Server MCP modulare per la messaggistica — piano tecnico

Nov 29, 2026 · @Nicolò

Il piano porta in 7 milestone (stima 38–49 giorni-uomo) a un server MCP scritto in Go, conforme alla spec MCP 2026-07-28: un gateway stateless espone un unico set di tool, mentre due connettori isolati in container gestiscono WhatsApp (whatsmeow) e Telegram (gotd/td). Tutto gira con Docker Compose e un solo database PostgreSQL.

## Obiettivi e perimetro

L'obiettivo è dare a un agente, locale o ospitato, la possibilità di leggere, cercare, attendere e inviare messaggi su WhatsApp e Telegram tramite una sola superficie di tool, con i guardrail applicati lato server e non affidati al modello.

**Obiettivi v1**

- Un solo modello dati e un solo set di tool per tutte le piattaforme: le differenze emergono come *capability* dichiarate, non come tool diversi.
- Connettori sostituibili: aggiungerne un terzo (Signal, Matrix, email) significa implementare un contratto gRPC, senza toccare il gateway.
- Due connettori supportati ufficialmente: WhatsApp (account personale, multi-device via whatsmeow) e Telegram (account utente via MTProto, con modalità bot opzionale).
- Pronto per l'esposizione su internet: autenticazione con scope, invio negato per default, audit di ogni azione di scrittura.
- Operatività semplice: `docker compose up`, un solo database da salvare, pairing e login da CLI.

**Fuori perimetro v1**

- Chiamate voce/video, stati e storie, liste broadcast.
- Multi-tenant: la v1 ha un solo proprietario, con più account per piattaforma.
- Invio massivo o marketing, escluso per design e per rischio ban.
- WhatsApp Business Cloud API ufficiale: candidato a terzo connettore, non in v1.

## Architettura

Il sistema separa ciò che può scalare da ciò che deve restare unico: un gateway MCP stateless e replicabile davanti a un connettore singleton per ogni account, ognuno nel suo container.

&#91;embedded content: architettura · gateway, connettori, database\]

Il client parla solo con il gateway; i connettori non sono esposti e tengono l'unica connessione permessa per account verso WhatsApp o Telegram. Le linee tratteggiate sono sistemi esterni.

**Perché processi separati e non plugin in-process**

- Un crash o un blocco di protocollo in un connettore non abbatte il gateway né l'altro connettore.
- Ogni connettore si aggiorna e si riavvia da solo: whatsmeow cambia spesso, gotd segue il suo ciclo.
- La spec 2026-07-28 rende il gateway replicabile dietro un load balancer qualsiasi, mentre una sessione WhatsApp o Telegram non può avere due istanze attive: separarli rispetta entrambi i vincoli.
- Il contratto gRPC permette connettori futuri in altri linguaggi. Per lo sviluppo locale lo stesso contratto gira in-process (`bufconn`), quindi resta disponibile una modalità a binario unico.

**Contratto del connettore (bozza)**

```protobuf
service Connector {
  rpc Describe(DescribeRequest) returns (AccountInfo);              // stato e capability
  rpc ListChats(ListChatsRequest) returns (ListChatsResponse);
  rpc GetChat(GetChatRequest) returns (GetChatResponse);           // dettagli e partecipanti
  rpc FetchHistory(FetchHistoryRequest) returns (stream Message);   // solo se history_fetch
  rpc Send(SendRequest) returns (SendResult);                       // testo, media, reazioni
  rpc MarkRead(MarkReadRequest) returns (Ack);
  rpc DownloadMedia(MediaRef) returns (stream MediaChunk);
  rpc StreamEvents(StreamEventsRequest) returns (stream Event);     // da un offset
  rpc AckEvents(AckEventsRequest) returns (Ack);
}
```

**Flusso in ingresso**: il connettore riceve l'evento di protocollo, lo normalizza e lo scrive nella propria outbox; `StreamEvents` lo consegna all'ingester, che fa upsert del messaggio e append nella tabella eventi in modo idempotente, poi conferma con `AckEvents`. Da lì lo vedono `wait_for_events` e le notifiche. Con più repliche del gateway, un solo ingester è attivo grazie a un advisory lock Postgres.

**Flusso in uscita**: chiamata del tool → verifica token e scope → policy (allowlist, limiti, eventuale conferma) → controllo `idempotency_key` → `Send` via gRPC → risultato e riga di audit.

## Scelte tecnologiche

Tutto in Go: whatsmeow e gotd/td sono librerie Go, e l'SDK MCP ufficiale per Go è Tier 1 e supporta già la spec 2026-07-28. Un solo linguaggio evita bridge tra runtime e produce binari statici in immagini distroless.

| Componente | Scelta | Motivazione |
| --- | --- | --- |
| Linguaggio | Go, ultima release stabile, `CGO_ENABLED=0` | Stesso linguaggio delle due librerie di protocollo; binario statico unico |
| SDK MCP | [modelcontextprotocol/go-sdk](https://github.com/modelcontextprotocol/go-sdk/releases) v1.8.x | v1.7.0 ha introdotto il supporto completo a 2026-07-28; v1.8.0 (14 set 2026) aggiunge hardening dei trasporti e `SetCacheable` |
| WhatsApp | [go.mau.fi/whatsmeow](https://whatsapp.checkleaked.cc/blog/whatsmeow-go-whatsapp-libraries), pin a commit | Libreria multi-device mantenuta (motore di mautrix-whatsapp), MPL-2.0; nessuna release taggata, solo pseudo-versioni |
| Telegram | [github.com/gotd/td](https://pkg.go.dev/github.com/gotd/td@v0.166.1) v0.166.x + gotd/contrib | MTProto 2.0 completo per utenti e bot, MIT; v0.166.1 del 15 nov 2026; middleware per rate limit e FLOOD\_WAIT |
| Contratto gateway↔connettori | gRPC + protobuf, gestito con `buf` | Contratto tipizzato e versionato; connettori futuri scrivibili in qualsiasi linguaggio |
| Database | PostgreSQL 17+, `pgx` v5 + `sqlc`, migrazioni `goose` | Messaggi, eventi, audit e sessioni in un solo posto; full-text search e `pg_trgm` nativi; sqlstore di whatsmeow supporta Postgres |
| Cache media | Volume locale con limite LRU (S3/MinIO opzionale) | I media si scaricano su richiesta; gli URL WhatsApp scadono |
| Configurazione | YAML + variabili d'ambiente (`koanf`), segreti come file | Compatibile con Docker secrets |
| Osservabilità | `log/slog` JSON, Prometheus, OpenTelemetry | gotd include instrumentazione OTel (`oteltg`) |
| CLI | Un binario `msgmcp` con sottocomandi (`gateway`, `connector`, `migrate`, `pair`, `login`, `token`) | Un'immagine, più ruoli: build e release semplici |

Usando Postgres anche per lo store di whatsmeow non serve il driver SQLite con CGO; per lo sviluppo locale resta disponibile il driver puro Go `modernc.org/sqlite`.

## Modello dati e superficie MCP

Il gateway espone 12 tool generici, con piattaforma e account come parametri, più resource template e un cursore di eventi. Con la spec 2026-07-28 non esistono più `initialize` né `Mcp-Session-Id`: lo stato tra chiamate passa in handle espliciti che il modello rimanda come argomenti ([blog MCP](https://blog.modelcontextprotocol.io/posts/2026-07-28/)), e qui sono il cursore eventi, i cursori di paginazione e gli id delle bozze.

### Identificatori

Ogni oggetto ha un id opaco `<connettore>:<account>:<id nativo>`, per esempio `wa:main:393331234567@s.whatsapp.net` o `tg:personal:-1001234567890`. L'agente non deve interpretarli, solo ripassarli.

### Entità

| Entità | Campi principali | Note |
| --- | --- | --- |
| Account | `id`, `connector`, `display_name`, `status` (connected, pairing, logged\_out, banned), `capabilities` | Uno per sessione di protocollo |
| Chat | `id`, `account_id`, `kind` (direct, group, channel), `title`, `unread`, `last_message_at`, `muted`, `archived` | Gruppi WhatsApp e supergruppi Telegram diventano `group` |
| Messaggio | `id`, `chat_id`, `sender_id`, `ts`, `direction`, `kind`, `text`, `reply_to_id`, `media_ref`, `edited_at`, `deleted`, `raw` (jsonb) | Chiave di idempotenza `(account_id, native_id)`; `kind` copre text, image, audio, video, document, sticker, location, contact, reaction, poll, system |
| Contatto | `id`, `account_id`, `display_name`, `phone` o `username`, `is_saved` | Ricerca fuzzy con `pg_trgm` |
| Evento | `seq` (bigserial), `type`, `payload`, `created_at` | Base del cursore: message.new, message.edited, message.deleted, receipt, chat.updated, account.status |
| Token | `id`, `name`, `scopes`, `secret_hash`, `expires_at`, `revoked_at` | Statico in M1; solo hash SHA-256, affiancato da OAuth in M5 e disattivabile |

Le **capability** di ogni account dichiarano cosa è possibile: `history_fetch`, `edit`, `delete_for_all`, `reactions`, `read_receipts`, `typing`, `max_upload_mb`, `formatting`. I tool restano gli stessi; se una capability manca, il tool risponde con un errore esplicito invece di fallire in modo opaco.

### Tool

| Tool | Tipo | Cosa fa |
| --- | --- | --- |
| `list_accounts` | lettura | Account, stato di connessione e capability |
| `list_chats` | lettura | Chat filtrate per account, testo, non lette, tipo; paginazione a cursore |
| `get_chat` | lettura | Dettagli e partecipanti di una chat |
| `get_messages` | lettura | Messaggi di una chat prima/dopo un punto, massimo 100 per pagina |
| `search_messages` | lettura | Full-text su tutti gli account, con filtri per chat, mittente e intervallo |
| `search_contacts` | lettura | Contatti per nome, numero o username |
| `wait_for_events` | lettura | Long-poll: restituisce gli eventi dopo un cursore (timeout massimo 25 s) e il cursore successivo |
| `get_media` | lettura | Immagini piccole come contenuto immagine inline, il resto come resource link |
| `send_message` | scrittura | Testo, con reply e menzioni; accetta `idempotency_key` |
| `send_media` | scrittura | Immagine, documento, audio o vocale con didascalia |
| `react` | scrittura | Reazione emoji a un messaggio |
| `mark_read` | scrittura | Segna come letto fino a un messaggio |

`react`, `edit_message` e `delete_message` restano fuori dalla checklist M4
implementata: `edit_message` e `delete_message` esistono ma sono disattivati per
default. I tool di lettura hanno `readOnlyHint: true`; quelli di scrittura `openWorldHint: true`. Tutti dichiarano `outputSchema` e restituiscono `structuredContent` più un breve riassunto testuale.

### Conferme e idempotenza

Se la policy di una chat richiede conferma, `send_message` non invia: risponde con `resultType: "input_required"` e una richiesta di elicitation con anteprima e destinatario, e il client ripete la chiamata con la risposta in `inputResponses` (Multi Round-Trip Requests). Poiché il client *ripete* la chiamata originale, l'handler non deve produrre effetti prima della conferma, e la `idempotency_key` (conservata 24 ore) impedisce doppi invii su retry di rete o di protocollo. Se il client non supporta l'elicitation, la chat in modalità conferma è trattata come negata.

### Consegna degli eventi in arrivo

MCP è request/response, quindi i messaggi in arrivo si espongono su tre livelli:

1. **Pull** con `wait_for_events`: funziona con qualsiasi client ed è la via principale.
2. **Notifiche** per i client che le supportano: resource per chat e `resources/updated` sullo stream unico `subscriptions/listen`, che in 2026-07-28 sostituisce le notifiche libere e le richieste GET separate ([go-sdk v1.7.0](https://github.com/modelcontextprotocol/go-sdk/releases)).
3. **Webhook in uscita** (M6, opzionale): POST firmato HMAC verso un runner di agenti, per agenti reattivi senza polling.

### Resource e cache

Resource template: `messaging://accounts`, `messaging://chats/{chat_id}`, `messaging://chats/{chat_id}/messages{?limit}`, `messaging://media/{media_id}` (blob). Le risposte di lista portano ora `ttlMs` e `cacheScope`: il catalogo tool è cacheabile, mentre i dati utente vanno marcati `private` tramite l'hook `ServerOptions.SetCacheable` del go-sdk.

## Connettore WhatsApp (whatsmeow)

Il connettore WhatsApp è un processo singleton per account: mantiene la sessione multi-device di whatsmeow, normalizza gli eventi nel modello comune e li consegna al gateway con semantica at-least-once.

**Sessione e store**

- `sqlstore.New(ctx, "postgres", dsn, log)` su uno schema dedicato (`wa_store`) con un ruolo Postgres che vede solo quello schema; nelle versioni attuali `sqlstore.New` e `GetFirstDevice` richiedono un `context.Context` ([guida whatsmeow](https://whatsapp.checkleaked.cc/blog/whatsmeow-go-whatsapp-libraries)).
- Un device = un account. Due processi sullo stesso device si scalzano a vicenda (`events.StreamReplaced`), quindi `replicas: 1` più un advisory lock Postgres all'avvio.
- I messaggi non vengono persistiti da whatsmeow: lo storico è responsabilità del nostro store dal momento del pairing.

**Pairing headless**

- Default: codice di abbinamento con `client.PairPhone(...)`, che restituisce un codice di 8 caratteri (es. `ABCD-1234`) da inserire sul telefono in *Dispositivi collegati*. Va chiamato dopo `Connect()`.
- Alternativa: QR con `GetQRChannel(ctx)` prima di `Connect()`, mostrato in terminale o in una pagina dell'admin interno.
- Comando: `docker compose run --rm connector-whatsapp pair --phone 39333...`.

**Eventi da gestire**

| Evento | Azione |
| --- | --- |
| `events.Message` | Normalizza testo, media, reply, menzioni; scarta i wrapper (effimeri, view-once, edit come protocol message); revoca → `message.deleted`; reazioni → `kind: reaction` |
| `events.Receipt` | Aggiorna consegna/lettura dei messaggi in uscita |
| `events.HistorySync` | Import a batch dello storico ricevuto al pairing, idempotente |
| `events.Connected` / `Disconnected` | Stato account e metrica `connector_connected` |
| `events.LoggedOut` | `status: logged_out`, blocco invii, alert: serve un nuovo pairing |
| `events.TemporaryBan` | `status: banned`, blocco totale invii fino a scadenza, alert |
| Contatti, push name, info gruppi | Aggiorna anagrafica contatti e chat |

**Identità**

- JID utente `@s.whatsapp.net`, gruppi `@g.us`, canali `@newsletter` (sola lettura in v1).
- WhatsApp usa sempre più identificativi `@lid` al posto del numero: il normalizzatore mappa LID e numero allo stesso contatto usando la mappatura dello store, così una conversazione non si spezza in due chat.

**Invio**

- `client.SendMessage(ctx, jid, &waE2E.Message{...})` con i tipi del pacchetto `proto/waE2E` (il vecchio `binary/proto` è deprecato).
- Reply e menzioni via `ExtendedTextMessage` + `ContextInfo`; media con `client.Upload` e poi `ImageMessage`, `DocumentMessage` o `AudioMessage` (vocale = ogg/opus con flag PTT).
- Conversione da Markdown dell'agente alla sintassi WhatsApp (`*grassetto*`, `_corsivo_`, `~barrato~`, blocchi monospazio).
- Igiene anti-ban, oltre alla policy: indicatore "sta scrivendo" opzionale, jitter tra invii, nessun invio a numeri mai visti in chat.

**Media in arrivo**

- Download pigro su `get_media` con `client.Download`, cache su volume. Se il server risponde 404/410 si chiede il re-upload con una media retry receipt.

**Limiti noti**

- Niente chiamate né liste broadcast; i messaggi di stato sono sperimentali. Il recupero on-demand di storico antecedente al pairing non è affidabile: lo store locale è la fonte di verità.

## Connettore Telegram (gotd/td)

Il connettore Telegram usa gotd/td su MTProto in due modalità dello stesso processo: **account utente** come default, perché dà la stessa visibilità del connettore WhatsApp, e **bot** come opzione senza rischio per l'account ma con visibilità ridotta. gotd supporta entrambe le autenticazioni con lo stesso client ([gotd/td](https://pkg.go.dev/github.com/gotd/td@v0.166.1)).

| Aspetto | Modalità utente | Modalità bot |
| --- | --- | --- |
| Credenziali | `api_id`/`api_hash` + telefono, codice, password 2FA | Token di BotFather (servono comunque `api_id`/`api_hash` per MTProto) |
| Chat visibili | Tutte quelle dell'account | Solo chat dove il bot è membro e messaggi diretti al bot |
| Storico | `messages.getHistory` su richiesta | Nessuno: solo gli update ricevuti da quando gira |
| Rischio account | Limitazioni o ban se il comportamento è aggressivo | Nessuno per l'account personale |
| Uso tipico | Assistente personale sulle proprie chat | Canale dedicato agente↔persona, gruppi di team |

**Bootstrap e sessione**

- Base sui pacchetti `telegram/user` e `telegram/bot` di gotd, che collegano già client, updates manager e peer manager.
- Session storage personalizzato su Postgres, cifrato con AES-GCM e chiave da Docker secret: la auth key Telegram equivale all'accesso completo all'account.
- Login headless: `docker compose run --rm -it connector-telegram login`, con `auth.NewFlow` per telefono, codice e 2FA; in alternativa QR login (`telegram/auth/qrlogin`). La password 2FA si gestisce con `srpguard`, che la tiene in memoria protetta e la cancella dopo l'uso.

**Update senza perdite**

- `telegram/updates` con state storage persistente (pts, qts, seq): dopo un riavvio o un downtime il manager recupera i gap e nessun messaggio va perso.
- Gli access hash dei peer si persistono, altrimenti dopo un riavvio non si possono più indirizzare utenti e canali.

**Rate limit e flood**

- Middleware di gotd/contrib per rate limit client-side e gestione di `FLOOD_WAIT_X`. Sopra una soglia (es. 30 s) il tool fallisce restituendo `retry_after` invece di bloccare la richiesta MCP.
- La documentazione di gotd raccomanda di leggere la guida *How To Not Get Banned* prima dell'uso: diventa requisito di M2.

**Invio e media**

- `telegram/message` per costruire i messaggi; conversione Markdown → entità con i pacchetti `message/markdown` o `message/html`, senza parsing a mano.
- `telegram/uploader` e `telegram/downloader` (multi-stream, con refresh dei file reference scaduti).
- Tipi di peer: utenti, gruppi base, supergruppi e canali. I topic dei forum arrivano in v1.1 come attributo `thread_id` della chat.

**Fuori perimetro**: chat segrete, legate al singolo dispositivo e cifrate end-to-end.

## Sicurezza

Il server dà a un agente la voce del proprietario su due piattaforme, quindi la regola di base è: lettura consentita, invio negato per default, ogni scrittura autorizzata da una policy e tracciata.

**Minacce principali**

1. Accesso non autorizzato all'endpoint pubblico.
2. Prompt injection: un messaggio in arrivo contiene istruzioni che spingono l'agente a inviare messaggi o a esfiltrare conversazioni.
3. Furto delle sessioni: chiavi del device WhatsApp e auth key Telegram danno pieno accesso agli account.
4. Comportamento automatico che porta a limitazioni o ban.

**Autenticazione in due fasi**

- **M1, token statici**: generati da CLI (`msgmcp token create --scopes ... --ttl 90d`), salvati solo come hash, con scope e scadenza. Bastano per client che permettono header personalizzati.
- **M5, OAuth 2.1**: il gateway fa da resource server. Pubblica la Protected Resource Metadata (RFC 9728) su `/.well-known/oauth-protected-resource`, valida i JWT (`iss`, `exp`, `aud` uguale all'URL canonico del server secondo RFC 8707) con il middleware `auth.RequireBearerToken` del go-sdk. L'authorization server è esterno (Keycloak, Authentik o Zitadel) e deve supportare i Client ID Metadata Documents: con 2026-07-28 la Dynamic Client Registration è deprecata a favore di CIMD ([blog MCP](https://blog.modelcontextprotocol.io/posts/2026-07-28/)).
- Scope: `messaging:read`, `messaging:send`, `media:read`, `admin`, eventualmente ristretti per account.

**Policy engine**

File YAML ricaricabile a caldo, valutato a ogni chiamata di scrittura prima di toccare il connettore:

```yaml
defaults:
  read: allow
  send: deny
rules:
  - match: { account: "wa:main", chat: "wa:main:393331234567@s.whatsapp.net" }
    send: allow
  - match: { account: "tg:personal", kind: group }
    send: confirm          # elicitation via MRTR
limits:
  per_chat: 10/min
  global: 60/hour
  new_recipients_per_day: 0
quiet_hours: "23:00-07:00 Europe/Rome"
read_only: false           # kill switch globale
```

**Mitigazioni contro la prompt injection**

- Il contenuto dei messaggi arriva all'agente solo in campi strutturati marcati come non fidati, mai in descrizioni di tool o in prompt del server.
- Un destinatario fuori allowlist è rifiutato anche se l'agente lo "vuole"; le chat sensibili richiedono conferma umana.
- Limiti di volume per chat e globali, più blocco degli invii a destinatari nuovi.

**Segreti e dati a riposo**

- Docker secrets per `api_hash`, chiave di cifratura delle sessioni e password del database.
- Sessione Telegram cifrata a livello applicativo; schema WhatsApp accessibile solo al ruolo del connettore; volumi su disco cifrato.
- Backup cifrati (restic o age), trattati come segreti perché contengono le sessioni.

**Audit e rete**

- Tabella `audit_log` append-only: identità del token, tool, hash e anteprima degli argomenti, esito, trace id.
- Solo il gateway è raggiungibile dal reverse proxy; Postgres sta su una rete interna senza uscita; l'admin API ascolta solo sulla rete interna.
- Rate limit al proxy usando gli header `Mcp-Method` e `Mcp-Name`, che 2026-07-28 rende obbligatori proprio per permettere routing e controlli senza leggere il body JSON.

## Deploy con Docker Compose

Il progetto distribuisce un solo `compose.yaml` generico che non decide come il traffico arriva al server MCP: per default il gateway è pubblicato solo su `127.0.0.1:8080`, e chi installa sceglie l'instradamento cambiando variabili o decommentando un blocco, senza toccare i servizi applicativi. Le opzioni sono documentate nei commenti del file.

| Servizio | Profilo | Reti | Note |
| --- | --- | --- | --- |
| `postgres` | sempre | backend | Unico stato persistente insieme ai volumi media |
| `migrate` | sempre | backend | Job una tantum, gli altri servizi lo attendono |
| `gateway` | sempre | backend, frontend | HTTP in chiaro su :8080; porta pubblicata su `${MCP_BIND:-127.0.0.1}:${MCP_PORT:-8080}`; admin solo via socket Unix con `docker compose exec` |
| `connector-whatsapp` | `whatsapp` | backend, egress | Singleton per account, non scalare |
| `connector-telegram` | `telegram` | backend, egress | Singleton per account, modalità `user` o `bot` |
| `cloudflared` | `tunnel` | frontend | Solo per l'opzione E |

`backend` è `internal: true` (nessuna uscita), `egress` serve solo ai connettori per raggiungere WhatsApp e Telegram, `frontend` porta la porta pubblicata e l'eventuale tunnel. I connettori si attivano con `COMPOSE_PROFILES=whatsapp,telegram`; il gateway segna offline un account il cui connettore non risponde.

**Opzioni di instradamento**

| Opzione | Quando | Cosa impostare |
| --- | --- | --- |
| A. Solo locale (default) | Client MCP sulla stessa macchina | Niente: `http://127.0.0.1:8080/mcp` |
| B. Proxy sull'host | Nginx, Caddy o HAProxy installati fuori da Docker | Proxy verso `127.0.0.1:<MCP_PORT>`; `MCP_PUBLIC_URL`; `TRUSTED_PROXIES` = gateway della rete frontend |
| C. Proxy in container | Traefik, Caddy, Nginx Proxy Manager in un altro progetto compose | Decommentare la rete esterna `proxy` (nome da `PROXY_NETWORK`); upstream `msgmcp-gateway:8080`; `ports` rimovibile |
| D. Traefik con label | Come C, con discovery automatica | Opzione C più il blocco `labels` commentato |
| E. Tunnel | Nessuna porta in ingresso sull'host | Profilo `tunnel` + `CLOUDFLARE_TUNNEL_TOKEN`, hostname verso `http://gateway:8080`; oppure `tailscale serve` sull'host |
| F. LAN senza TLS | Solo test | `MCP_BIND=0.0.0.0`: i token viaggiano in chiaro |

In tutte le opzioni esposte `MCP_PUBLIC_URL` deve coincidere esattamente con l'URL esterno, perché è anche l'audience attesa nei token OAuth. `TRUSTED_PROXIES` resta vuoto finché non c'è un proxy: senza, il gateway ignora `X-Forwarded-*` e il rate limit per IP non è aggirabile con header falsi.

**Immagine**: build multi-stage, binario con `CGO_ENABLED=0` copiato in `gcr.io/distroless/static:nonroot`, filesystem in sola lettura e `tmpfs` per `/tmp`. Multi-arch amd64/arm64, così gira anche su un single-board computer.

**Operazioni ricorrenti**

- Pairing WhatsApp: `docker compose run --rm connector-whatsapp pair --phone 39333...`
- Login Telegram: `docker compose run --rm -it connector-telegram login`
- Token: `docker compose exec gateway msgmcp token create --scopes messaging:read,messaging:send --ttl 90d`
- Stato: `docker compose exec gateway msgmcp status` (account, connessione, lag eventi)

**Requisiti per qualsiasi proxy o tunnel** (fuori dal perimetro del progetto, ma documentati)

- Inoltrare `/mcp` e `/.well-known/oauth-protected-resource`.
- Disattivare il buffering delle risposte (`proxy_buffering off` su Nginx) e portare il timeout di lettura ad almeno 120 s, per il long-poll di `wait_for_events` e lo stream `subscriptions/listen`.
- Preservare `Host` e impostare `X-Forwarded-For` / `X-Forwarded-Proto`.
- Consigliati: limite sul body e rate limit per `Mcp-Name` sui tool di invio.

**Backup**: `pg_dump` notturno cifrato con restic. Il dump contiene le sessioni, quindi il ripristino su un host pulito riporta online gli account senza nuovo pairing.

## Osservabilità, test e CI

I test reggono il progetto su tre livelli: un connettore finto per testare il gateway senza rete, una suite di contratto che ogni connettore deve superare e il conformance test ufficiale MCP per la superficie esterna.

**Osservabilità**

- Log `slog` in JSON con redazione per default: si loggano id e metadati, mai il testo dei messaggi.
- Metriche Prometheus: `connector_connected{account}`, `messages_ingested_total`, `send_total{result}`, `flood_wait_seconds`, `event_lag_seconds`, latenza per tool.
- Tracce OpenTelemetry dal client al connettore: la spec documenta le chiavi W3C Trace Context (`traceparent`, `tracestate`, `baggage`) in `_meta` ([release candidate MCP](https://blog.modelcontextprotocol.io/posts/2026-07-28-release-candidate/)), che il gateway propaga via gRPC.
- `/healthz` per liveness, `/readyz` che controlla database e stato dei connettori.

**Test**

| Livello | Cosa copre | Strumento |
| --- | --- | --- |
| Unit | Normalizzatori WhatsApp/Telegram → modello comune, policy engine, conversione formattazione | Golden file da eventi registrati e anonimizzati |
| Contratto | Qualsiasi connettore rispetta l'API gRPC: idempotenza, ordinamento eventi, errori di capability | Pacchetto `connectortest` riusabile + connettore finto |
| Protocollo MCP | Stateless, `server/discover`, MRTR, header obbligatori | Suite di conformance ufficiale, che il go-sdk stesso esegue in CI |
| Integrazione Telegram | Login, update, recupero gap, flood wait | Server di test in Go di gotd (`tgtest`) e test DC di Telegram |
| Integrazione WhatsApp | Pairing, invio/ricezione, riconnessione | Runbook manuale su numero di test: niente test automatici sui server reali |
| Sicurezza | Auth negativa, policy, corpus di messaggi con injection | Test dedicati in CI |

**CI/CD (GitHub Actions)**

- `golangci-lint`, `go test -race`, `govulncheck`, `buf lint` + `buf breaking` sul contratto gRPC.
- Build multi-arch con SBOM e firma cosign, push su GHCR al tag.
- Renovate settimanale. whatsmeow non ha release taggate e usa pseudo-versioni legate ai commit: ogni aggiornamento passa dallo smoke test manuale prima del deploy.

## Milestone

Sette milestone sequenziali, 38–49 giorni-uomo in totale: a circa 10 ore a settimana corrispondono a 7–9 mesi. Telegram viene prima di WhatsApp perché ha API ufficiali, un ambiente di test e un rischio ban più basso, quindi valida architettura e contratto prima della parte più fragile.

&#91;embedded content: roadmap · 7 milestone con criteri di uscita\]

Il riquadro tratteggiato a destra di ogni milestone è il criterio che la chiude; sotto, le attività di ciascuna.

### M0 · Fondamenta (3–4 gg)

Stato: completata il 30 novembre 2026.

- [x] Monorepo Go: `cmd/msgmcp`, `internal/gateway`, `internal/connector/{whatsapp,telegram}`, `proto/`, `pkg/connectorsdk`
- [x] Contratto gRPC v0 in `proto/connector/v1`, con `buf lint` e `buf breaking`
- [x] Schema Postgres iniziale (account, chat, messaggi, eventi, audit) con goose
- [x] Dockerfile multi-stage distroless e compose con postgres, migrate, gateway
- [x] CI: lint, test con race detector, govulncheck, build dell'immagine

### M1 · Gateway MCP minimo (4–5 gg)

Stato: completata il 30 novembre 2026.

- [x] `StreamableHTTPHandler` del go-sdk con `Stateless = true`: è la condizione per servire 2026-07-28 via HTTP ([go-sdk v1.7.0](https://github.com/modelcontextprotocol/go-sdk/releases))
- [x] Tool di lettura (`list_accounts`, `list_chats`, `get_chat`, `get_messages`) sul connettore finto
- [x] Token statici con scope, hash e scadenza; CLI `token create` e `token revoke`
- [x] `outputSchema`, errori strutturati, paginazione a cursore
- [x] Conformance test MCP in CI e prova con un client reale via HTTPS

Le aggiunte a `GetChat`, ai filtri di `ListChats` e a `next_page_token` sono
additive e non-breaking. La suite ufficiale 2026-07-28 è eseguita sugli scenari
applicabili (`tools-list`, `caching`, `dns-rebinding-protection`,
`server-stateless` con baseline per i tool diagnostici non implementati).

### M2 · Connettore Telegram (7–9 gg)

Stato: completata il 30 novembre 2026.

- [x] Login utente da CLI (codice, 2FA con `srpguard`) e modalità bot
- [x] Session storage cifrato su Postgres; updates manager con stato persistente
- [x] Normalizzazione degli update, outbox, `StreamEvents` e `AckEvents`
- [x] `FetchHistory`, invio testo con entità, `MarkRead`
- [x] Middleware floodwait e rate limit; test con `tgtest`
- [x] Allowlist di invio minima già qui, per fare test reali in sicurezza prima di M5

M2 ha aggiunto in modo additivo `TextContent.formatting` e
`Receipt.up_to_message_id` al contratto gRPC. Il gateway espone anche
`send_message` e `mark_read` (scope `messaging:send`), mentre l'allowlist del
connettore, se configurata, limita i destinatari; una allowlist vuota consente
l'invio a qualsiasi chat. L'ingester del gateway e
`wait_for_events` restano in M4, quindi in M2 `StreamEvents`/`AckEvents` sono
testati a livello di connettore. I limiti noti sono: solo testo, niente
`mention_ids`, chat archiviate non elencate e receipt Telegram limitati
all'high-water mark.

### M3 · Connettore WhatsApp (8–10 gg)

Stato: completata il 1 dicembre 2026.

- [x] sqlstore sullo schema `wa_store`, advisory lock per il singleton
- [x] Pairing con `PairPhone` e QR da CLI
- [x] Normalizzazione di messaggi, edit, revoche, reazioni e receipt; mappatura LID ↔ numero
- [x] Import di `HistorySync` a batch e idempotente
- [x] Invio testo e reply con menzioni; conversione della formattazione
- [x] Gestione di `LoggedOut`, `TemporaryBan`, `StreamReplaced` con stato account e alert

M3 non modifica il contratto gRPC: `TextContent.formatting` e `mention_ids`
bastano per WhatsApp. WhatsApp non espone API per elencare chat o leggere lo
storico, quindi il connettore mantiene un mirror locale (`whatsapp_chats`,
`whatsapp_chat_aliases`, `whatsapp_messages`) usato dai tool di lettura; da M4
l'ingester del gateway diventerà il modello pubblico. Il pairing importa lo
storico iniziale in una finestra di grazia configurabile (`pair_sync_timeout`,
default 120 s), altrimenti il primo `HistorySync` andrebbe perso. I limiti noti
sono: testo e, da M4, media in uscita (reazioni, edit e delete inviati restano
fuori dal perimetro M4), canali `@newsletter` in sola lettura, nessun recupero affidabile dello
storico precedente al pairing e sessione whatsmeow protetta da ruolo Postgres
dedicato e volume cifrato (la cifratura applicativa del database whatsmeow non
fa parte della v1). Il pairing richiede il connettore fermo perché il lock
singleton è per account.

### M4 · Media, ricerca, eventi (6–8 gg)

Stato: completata il 2 dicembre 2026.

- [x] Upload e download media su entrambi i connettori, cache LRU su volume
- [x] `get_media` (inline per immagini piccole, resource link per il resto) e `send_media`
- [x] Full-text search con `tsvector` (configurazioni `italian` e `simple`) e `search_contacts` con `pg_trgm`
- [x] `wait_for_events` long-poll con cursore; ingester con advisory lock
- [x] Resource template e notifiche su `subscriptions/listen`

M4 aggiunge in modo additivo `ListContacts` e i metadati sul primo chunk di
`DownloadMediaResponse` al contratto gRPC. Il gateway ora ha un read model
proprio: l'ingester consuma l'outbox dei connettori, fa upsert idempotente di
account, chat, messaggi e contatti, e appende gli eventi con
`events.source_seq` come chiave di replay. `wait_for_events` legge da lì e
long-poll per al massimo 25 s; le notifiche `resources/updated` sono best
effort e locali alla replica che esegue l'ingester, quindi il pull resta la via
affidabile con più repliche. La ricerca copre i messaggi ingeriti dal gateway:
non c'è un backfill storico aggiuntivo oltre all'outbox dei connettori. I media
usano una cache LRU su volume, ritornano inline solo immagini raster piccole e
non c'è transcodifica, scansione antivirus o cifratura applicativa della cache;
la tabella `events` non ha ancora una retention.

### M5 · Sicurezza di produzione (6–8 gg)

Stato: completata il 1 dicembre 2026. M5 è stata implementata prima di M4 perché
non dipende dall'ingester, dai media o dalla ricerca.

- [x] OAuth 2.1 resource server: metadata su `/.well-known/oauth-protected-resource`, `auth.RequireBearerToken`, validazione dell'audience
- [x] Integrazione con l'authorization server scelto, via CIMD
- [x] Policy engine completo: limiti, quiet hours, nuovi destinatari, kill switch, hot reload
- [x] Conferme via MRTR, `idempotency_key`, audit log
- [x] Cifratura delle sessioni, Docker secrets, reti separate, filesystem in sola lettura
- [x] Checklist di sicurezza: test negativi di auth, corpus di injection, rate limit

M5 aggiunge un resource server OAuth 2.1 con JWT asimmetrici, PRM RFC 9728,
discovery RFC 8414, cache JWKS e verifica di issuer/audience/scope. I token
statici M1 restano affiancati e si disattivano con `oauth.allow_static_tokens`.
L'authorization server è esterno e deve supportare i Client ID Metadata
Documents (CIMD); `msgmcp oauth check` verifica metadata, JWKS e CIMD.

La policy è un file YAML ricaricato a caldo: invio negato per default, regole
per account/chat/kind, `read_only` come kill switch, quiet hours, limiti per
chat/globali/nuovi destinatari persistenti su Postgres (`send_attempts`). Le
conferme usano MRTR e uno `requestState` firmato con HMAC, perché il gateway è
stateless; funzionano con i client 2026-07-28 e falliscono in modo esplicito con
gli altri. Ogni scrittura produce una riga in `audit_log`, resa append-only con
un trigger; se l'audit non è scrivibile l'invio è rifiutato.

Per le sessioni: Telegram resta cifrata a livello applicativo; WhatsApp usa il
ruolo Postgres dedicato e il volume cifrato previsti dalla sezione Sicurezza,
non una cifratura applicativa della libreria. Il deployment di produzione usa
`compose.secrets.yaml` e `deploy/secrets.sh` per database URL, password,
chiave di conferma, credenziali Telegram e DSN WhatsApp; rootfs in sola
lettura, reti separate e `cap_drop` erano già attivi da M0.

### M6 · Operatività e v1.0 (4–5 gg)

Stato: completata il 2 dicembre 2026, con il webhook opzionale rimandato.

- [x] Metriche, tracce OTel con propagazione di `traceparent`, dashboard
- [x] Backup cifrati e prova di restore su host pulito
- [x] Documentazione: README, runbook di pairing e re-link, guida per scrivere un connettore
- [x] Release multi-arch firmata v1.0.0 (workflow pronto; il tag è pubblicato dal maintainer)
- [ ] Webhook in uscita firmato HMAC (opzionale, rimandato)

M6 aggiunge metriche Prometheus e tracce OpenTelemetry con propagazione W3C
dall'header HTTP, dai `_meta` della spec 2026-07-28 e via gRPC fino ai
connettori; `audit_log.trace_id` è correlato allo span attivo. L'endpoint
`/metrics` è separato dal piano MCP e non è autenticato: resta su loopback o
sulla rete interna. Lo stack `compose.observability.yaml` include collector,
Prometheus, Tempo e una dashboard Grafana provisionata.

I backup usano `pg_dump` e age: il database e i segreti delle sessioni sono in
un unico archivio cifrato, mentre la chiave privata age resta fuori
dall'archivio e va conservata offline. `deploy/restore.sh` verifica il checksum,
rifiuta percorsi non sicuri, non sovrascrive segreti esistenti senza `--force` e
stampa i conteggi delle tabelle; la CI prova dump, cifratura, decrypt e restore
su un database vuoto, e verifica che `audit_log` resti append-only.

La release è prodotta da `.github/workflows/release.yml` su un tag `v*.*.*`:
binari Linux/macOS amd64/arm64, SBOM, checksum e immagine multi-arch su GHCR
firmati con cosign keyless. Il webhook in uscita richiesto come opzionale non è
implementato in v1.0.0: il design previsto resta un POST HMAC con cursore
durevole e semantica at-least-once.

## Rischi e mitigazioni

Il rischio più alto è fuori dal codice: whatsmeow è un client non ufficiale, e già a maggio 2025 l'issue #810 ha documentato avvisi e ban anche su account a basso volume che si limitavano a rispondere ([guida whatsmeow](https://whatsapp.checkleaked.cc/blog/whatsmeow-go-whatsapp-libraries)).

| Rischio | Probabilità / impatto | Mitigazione |
| --- | --- | --- |
| Ban o avviso sull'account WhatsApp | Media / alto | Numero secondario o dedicato; nessun invio a sconosciuti; limiti di volume; stop automatico su `TemporaryBan`; WhatsApp Business Cloud API come piano B |
| Rottura del protocollo WhatsApp lato server | Alta nel tempo / alto | Pin a commit, Renovate settimanale, smoke test, rilascio rapido; seguire la stanza Matrix di whatsmeow |
| Prompt injection dai messaggi in arrivo | Alta / alto | Invio negato per default, allowlist, conferme MRTR, contenuti marcati non fidati, audit |
| Furto di sessioni o backup | Bassa / critico | Cifratura applicativa, rete interna, segreti, backup cifrati; revoca da telefono (dispositivi collegati, sessioni attive) |
| FLOOD\_WAIT o limitazioni Telegram | Media / medio | Middleware floodwait e rate limit, modalità bot come alternativa |
| Evoluzione della spec MCP | Media / medio | go-sdk Tier 1; deprecazioni con finestra minima di 12 mesi; `ServerOptions.SupportedProtocolVersions` esplicito |
| Client MCP non aggiornati a 2026-07-28 | Media / basso | Il go-sdk mantiene la compatibilità con 2025-11-25 su ogni endpoint; MRTR ha uno shim per client legacy |
| Conservazione di messaggi di terzi | Media / medio | Retention configurabile, cancellazione per chat, log senza contenuti, dati self-hosted |

## Decisioni aperte

Sei scelte vanno chiuse prima di M2; le prime due cambiano il rischio dell'intero progetto.

- [ ] Numero WhatsApp: secondario/dedicato o account principale?
- [ ] Telegram: modalità utente come default (proposta) o solo bot?
- [ ] Retention dei messaggi: tutto lo storico o una finestra (es. 90 giorni)?
- [x] Authorization server per M5: esterno e configurabile (Keycloak, Authentik o Zitadel); CIMD verificato con `msgmcp oauth check`.
- [ ] Supporto ai client legacy 2025-11-25 oltre a 2026-07-28?
- [ ] Trascrizione delle note vocali (modello locale) in v1.x o fuori perimetro?

## Fonti

- [The 2026-07-28 Specification — blog MCP](https://blog.modelcontextprotocol.io/posts/2026-07-28/)
- [MCP 2026-07-28 release candidate — blog MCP](https://blog.modelcontextprotocol.io/posts/2026-07-28-release-candidate/)
- [Specifica MCP (versione corrente)](https://modelcontextprotocol.io/specification/latest.md)
- [Release di modelcontextprotocol/go-sdk](https://github.com/modelcontextprotocol/go-sdk/releases)
- [gotd/td v0.166.1 — pkg.go.dev](https://pkg.go.dev/github.com/gotd/td@v0.166.1)
- [whatsmeow and Go WhatsApp Libraries: A Developer Guide](https://whatsapp.checkleaked.cc/blog/whatsmeow-go-whatsapp-libraries)
- [tulir/whatsmeow — GitHub](https://github.com/tulir/whatsmeow)
