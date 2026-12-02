# Runbook operativo

Procedure per login, ri-link, backup, osservabilità e incident response. Il
modello di minaccia e le scelte di progetto sono in [PLAN.md](../PLAN.md); la
checklist di sicurezza è in [SECURITY.md](../SECURITY.md).

## 1. Stato rapido

```sh
docker compose ps
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
docker compose logs --tail=100 gateway
docker compose logs --tail=100 connector-telegram connector-whatsapp
```

Per l'elenco account e lo stato dei connettori usa `list_accounts` dal client
MCP. `connector_connected` è disponibile anche in Prometheus
(vedi [observability.md](observability.md)).

## 2. Telegram

### Login iniziale

1. Crea un'applicazione su <https://my.telegram.org> e imposta
   `TELEGRAM_API_ID` e `TELEGRAM_API_HASH` in `.env`.
2. Genera una chiave di sessione e mettila in `TELEGRAM_SESSION_KEY`:

   ```sh
   openssl rand -base64 32
   ```

   Conservala insieme al backup: senza di essa la sessione su Postgres non è
   decifrabile e serve un nuovo login.

3. Con i segreti pronti:

   ```sh
   docker compose --profile telegram run --rm -it connector-telegram login
   ```

   Il comando legge il codice e, se presente, la password 2FA senza echo.

4. Avvia il connettore:

   ```sh
   docker compose --profile telegram up -d connector-telegram
   ```

### Re-link dopo `logged_out`

Sintomi: `list_accounts` mostra `logged_out`, i log del connettore riportano
`authorization lost`, oppure l'account non compare più.

1. Non cancellare `telegram_session_key` né il database: il problema è la
   sessione remota, non la chiave.
2. Revoca la sessione dall'app Telegram (Dispositivi collegati) se richiesto.
3. Rifai il login con il comando del punto 2.1.
4. Riavvia il connettore e verifica `list_accounts` e una chat con
   `list_chats`.

### Cambio della chiave di sessione

Ruotare `TELEGRAM_SESSION_KEY` rende illeggibile la sessione esistente: dopo la
rotazione serve un nuovo login. Fai la rotazione insieme al backup e documenta
la nuova chiave.

## 3. WhatsApp

### Pairing con codice

1. Imposta `WHATSAPP_ACCOUNT_ID` e, se vuoi, `MSGMCP_WHATSAPP_STORE_DSN`.
2. Con il connettore fermo (il lock è singleton per account):

   ```sh
   docker compose --profile whatsapp run --rm connector-whatsapp pair --phone 393331234567
   ```

   Inserisci il codice mostrato nel telefono (Dispositivi collegati). La
   finestra `--sync-timeout` (default 120 s) importa lo storico iniziale.

3. Avvia il connettore:

   ```sh
   docker compose --profile whatsapp up -d connector-whatsapp
   ```

### Pairing con QR

```sh
docker compose --profile whatsapp run --rm connector-whatsapp pair --qr
```

Scansiona il QR dal telefono. Il QR contiene un segreto temporaneo: non
condividerlo e non incollarlo nei log.

### Re-link forzato

Dopo un logout, un ban risolto o una sessione sostituita:

```sh
docker compose stop connector-whatsapp
docker compose --profile whatsapp run --rm connector-whatsapp pair --force --phone 393331234567
docker compose --profile whatsapp up -d connector-whatsapp
```

`--force` sostituisce il device esistente. Se l'account è `banned`, attendi la
scadenza del ban prima di riprovare; un nuovo pairing non lo anticipa.

### Nota sui media

WhatsApp non espone uno storico server-side: i messaggi e i media precedenti al
pairing non sono recuperabili. La cache media locale è un LRU e non è un
archivio permanente.

## 4. Token e accesso

```sh
docker compose exec gateway /msgmcp token create \
  --name agent --scopes messaging:read,messaging:send --ttl 90d
docker compose exec gateway /msgmcp token revoke <id-o-token>
```

Il plaintext di un token statico è mostrato una sola volta. Con OAuth attivo,
la revoca avviene sull'authorization server e il gateway valida il JWT alla
scadenza.

## 5. Policy e kill switch

La policy è montata read-only e ricaricata entro circa 2 secondi (o subito con
`SIGHUP`). Per fermare gli invii:

```yaml
read_only: true
```

Verifica che il reload sia riuscito nei log (`policy reloaded`) e che le
letture continuino a funzionare. Se il file non è valido resta attiva l'ultima
policy valida: correggi il YAML o riavvia il gateway.

## 6. Backup e restore

Vedi [backup.md](backup.md). In sintesi:

```sh
make backup
make restore ARCHIVE=backups/msgmcp-....tar.age
```

La prova di restore su host pulito è descritta nello stesso documento.

## 7. Osservabilità

```sh
# Con lo stack di osservabilità attivo
docker compose -f compose.yaml -f compose.observability.yaml \
  --profile observability up -d
```

- Prometheus: <http://127.0.0.1:9090>
- Grafana: <http://127.0.0.1:3000>
- `/metrics` del gateway: `http://127.0.0.1:8081/metrics` in locale, oppure
  `http://gateway:8081/metrics` dalla rete interna.

Per una verifica delle tracce invia una chiamata con `traceparent` (esempio in
[observability.md](observability.md)) e cerca lo stesso id in Tempo e in
`audit_log.trace_id`.

## 8. Incident response

1. **Ferma gli invii**: `read_only: true` nella policy, attesa del reload o
   `SIGHUP`.
2. **Revoca i token** sospetti con `token revoke`; disabilita il client
   sull'authorization server se usi OAuth.
3. **Sessione Telegram compromessa**: revoca il dispositivo dall'app, ruota la
   chiave di sessione, rifai `login`.
4. **Sessione WhatsApp compromessa**: `pair --force` con un nuovo pairing,
   valuta la revoca dei dispositivi dal telefono.
5. **Backup o chiave age compromessi**: considera compromesse le sessioni;
   revoca e rifai login/pairing; ruota i token; conserva i log e `audit_log`.
6. **Database compromesso**: ripristina l'ultimo backup verificato su un host
   pulito, ruota tutti i segreti e i token, analizza `audit_log`.

## 9. Comandi utili

```sh
docker compose exec gateway /msgmcp version
docker compose exec gateway /msgmcp healthcheck --url http://127.0.0.1:8080/readyz
docker compose exec gateway /msgmcp healthcheck --grpc connector-telegram:9090
docker compose exec gateway /msgmcp oauth check --issuer https://auth.example.com
```
