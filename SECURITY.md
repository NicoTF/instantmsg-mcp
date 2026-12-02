# Sicurezza di produzione — checklist M5/M6

Questo documento raccoglie i controlli da verificare prima di esporre `msgmcp`
su internet. Il modello di minaccia e le scelte di progetto sono in
[PLAN.md](PLAN.md); l'architettura OAuth è in [docs/oauth.md](docs/oauth.md).

## 1. Autenticazione

- [ ] `gateway.public_url` (o `MCP_PUBLIC_URL`) coincide **esattamente** con
      l'URL esterno: è l'audience attesa nei JWT e il `resource` della PRM.
- [ ] OAuth configurato (`oauth.issuer`) e verificato con
      `msgmcp oauth check --issuer <URL>`: discovery RFC 8414, JWKS raggiungibile,
      PKCE e CIMD dichiarati dall'AS.
- [ ] `oauth.allow_static_tokens: false` se non servono più i token M1.
- [ ] Il reverse proxy inoltra `/mcp` e
      `/.well-known/oauth-protected-resource*` e termina TLS.
- [ ] `401` include `WWW-Authenticate: Bearer resource_metadata="..."`.
- [ ] Scope: `messaging:read` per la lettura, `messaging:send` per le scritture;
      `admin` non è usato dalla v1.
- [ ] Rotazione dei token statici: revoca con `msgmcp token revoke` e creazione
      di un nuovo token; il plaintext non è recuperabile.

Test negativi automatici: token assente, malformato, scaduto, revocato, issuer e
audience errati, firma non valida, `alg: none`, HS256, kid sconosciuto, scope
insufficiente. Sono in `internal/auth`, `internal/gateway/http_test.go` e
`internal/gateway/security_test.go`.

## 2. Policy e invii

- [ ] `policy/policy.yaml` montata read-only e versionata; nessun `send: allow`
      ampio o `match` vuoto.
- [ ] `read_only: true` provato in staging: le scritture falliscono, le letture
      continuano. Il file viene ricaricato entro ~2s o subito con `SIGHUP`.
      Attenzione: se il reload fallisce (YAML non valido) resta attiva l'ultima
      policy valida; controlla i log `policy reload failed` e, per un kill
      switch urgente, verifica che il reload sia andato a buon fine.
- [ ] Limiti `per_chat`, `global`, `new_recipients_per_day` allineati al rischio
      di ban della piattaforma; il default sicuro è `new_recipients_per_day: 0`.
- [ ] `quiet_hours` configurate con una timezone IANA valida.
- [ ] `gateway.confirmation_key` (o `_file`) presente se la policy contiene
      `send: confirm`; conservata come segreto e inclusa nel backup.
- [ ] Le conferme MRTR sono provate con un client 2026-07-28: accept esegue una
      sola volta, decline/cancel non inviano nulla.
- [ ] L'allowlist del connettore resta configurata come secondo strato.

Limite noto: la conferma è valida solo per client che implementano MRTR. Il
gateway è stateless e non può iniziare una richiesta server→client.

## 3. Audit

- [ ] `audit_log` cresce e non è modificabile: `UPDATE`/`DELETE` falliscono.
- [ ] Ogni invio autorizzato ha una riga `allowed`; i rifiuti hanno `denied` e un
      codice; gli errori del connettore hanno `error`.
- [ ] Le anteprime non contengono testo dei messaggi; gli hash sì (per
      correlazione), quindi trattare il database come dato sensibile.
- [ ] Il database è incluso nei backup cifrati; conservare l'audit secondo la
      policy di retention (append-only, nessuna cancellazione applicativa).
- [ ] Se l'audit non è scrivibile il gateway rifiuta gli invii: monitorare gli
      errori `audit log is unavailable`.
- [ ] I `traceparent` in ingresso (header HTTP o `_meta` MCP) finiscono in
      `audit_log.trace_id` e vengono propagati via OTel/gRPC ai connettori.

## 4. Segreti e dati a riposo

- [ ] In produzione usare l'overlay:
      `docker compose -f compose.yaml -f compose.secrets.yaml up --build -d`.
- [ ] Generare i file con `./deploy/secrets.sh`; `secrets/` non è nel repository
      né nel build context.
- [ ] Verificare che `docker inspect` non mostri password, chiavi o DSN nei
      valori d'ambiente dei container.
- [ ] Backup della `telegram_session_key` e della `confirmation_key` insieme al
      database: senza la prima la sessione Telegram non è decifrabile; senza la
      seconda le conferme pendenti scadono (nessun danno permanente).
- [ ] La chiave privata age (`secrets/age.key`) non è nell'archivio cifrato:
      conservala offline e separata dal backup.
- [ ] Sessione WhatsApp: ruolo Postgres dedicato (`whatsapp.store_dsn`) che vede
      solo `wa_store`, volume su disco cifrato. La cifratura applicativa del
      database whatsmeow non fa parte della v1.
- [ ] DB e volumi su storage cifrato; backup `pg_dump` cifrati con age e prova
      di restore su un host pulito (`docs/backup.md`). La chiave privata
      `secrets/age.key` resta fuori dall'archivio e va conservata offline.

## 5. Rete e container

- [ ] Solo il gateway è raggiungibile dal reverse proxy; Postgres e connettori
      non hanno porte pubblicate.
- [ ] `backend` è `internal: true`; i connettori usano `egress` solo per
      WhatsApp/Telegram; il gateway non è su `egress`.
- [ ] Container non-root, rootfs `read_only`, `tmpfs /tmp`, `cap_drop: ALL`,
      `no-new-privileges: true`.
- [ ] Timeout e limiti del proxy: body limit, timeout di lettura ≥120s per i
      long-poll, `proxy_buffering off`.
- [ ] `TRUSTED_PROXIES`/header inoltrati gestiti correttamente se c'è un proxy
      (il rate limit per IP è una responsabilità del proxy).

## 6. Prompt injection

- [ ] Il server dichiara nelle istruzioni che testo, titoli e metadati sono dati
      non fidati.
- [ ] La policy limita i destinatari e i volumi indipendentemente da ciò che
      chiede il modello.
- [ ] Le chat sensibili usano `send: confirm`.
- [ ] Nessun testo di messaggio compare in log, audit preview o descrizioni tool.
- [ ] Il corpus di injection (`internal/gateway/injection_test.go`) passa in CI.

## 7. Incident response

1. Attivare il kill switch: `read_only: true` in `policy/policy.yaml` (o
   `kill -HUP` al gateway dopo la modifica).
2. Revocare i token statici sospetti (`msgmcp token revoke`).
3. Se serve, ruotare `oauth.issuer`/JWKS o disabilitare il client nell'AS.
4. Ruotare `confirmation_key` solo dopo aver svuotato le conferme pendenti
   (scadono in pochi minuti).
5. In caso di compromissione di una sessione Telegram: revocare la sessione
   dall'app, rifare `login`; per WhatsApp: `pair --force` e nuova sessione.
6. Conservare `audit_log` e i log del proxy per l'analisi.

## 8. Release e supply chain

- [ ] La release è prodotta solo dal workflow su tag `v*.*.*`; verificare
      l'immagine e i checksum con `cosign verify` / `cosign verify-blob`
      (comandi in `docs/release.md`).
- [ ] L'immagine GHCR ha SBOM e provenance; conservare i digest usati in
      produzione.
- [ ] Non distribuire build locali con `version=dev` come release.

## 9. Limiti noti

- Solo JWT: i token opachi richiedono introspezione e non sono supportati.
- Le conferme richiedono MRTR (client 2026-07-28).
- Nessuna cifratura applicativa del database whatsmeow.
- Nessun admin API: `admin` è riservato.
- Il webhook in uscita firmato HMAC, opzionale in M6, non è implementato in
  v1.0.0.
- `/metrics` non è autenticato: contiene solo metadati operativi, ma va tenuto
  su loopback o sulla rete interna. Non pubblicarlo tramite il reverse proxy.
- Le tracce OpenTelemetry non contengono testo dei messaggi; contengono id
  account, nomi tool e route. Il collector e il backend di tracce vanno
  protetti come il resto dell'infrastruttura.
- La cache media e la tabella `events` non hanno cifratura applicativa né
  retention: proteggi il volume con cifratura del disco e applica una politica
  di retention quando sarà decisa. I media sono dati non fidati: non vengono
  eseguiti né interpretati, e solo immagini raster piccole sono restituite
  inline (niente SVG/HTML). Il body HTTP e i media sono limitati da
  `gateway.max_request_mb` e `gateway.media_*`; `send_media` richiede
  `messaging:send`, `get_media` richiede `media:read`.
- Le notifiche `resources/updated` sono best effort e locali alla replica che
  esegue l'ingester; `wait_for_events` resta la via affidabile.
