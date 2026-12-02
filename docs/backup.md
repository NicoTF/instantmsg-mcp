# Backup cifrati e ripristino

Il backup include il database Postgres completo (sessioni Telegram e WhatsApp,
messaggi, eventi, audit) e, per default, i file in `secrets/` necessari a
riportare online gli account: `telegram_session_key`, `confirmation_key`,
`whatsapp_store_dsn`. Il dump contiene quindi materiale equivalente a una
credenziale: l'archivio va trattato come un segreto.

La chiave privata age (`secrets/age.key`) **non** viene mai inclusa
nell'archivio, perché senza di essa il backup sarebbe inutile. Conservala
offline, separata dal backup.

## Preparazione

```sh
cp .env.example .env
./deploy/secrets.sh
```

Se `age-keygen` è installato, `deploy/secrets.sh` crea:

- `secrets/age.key` — chiave privata, da stampare o copiare su un supporto
  offline;
- `secrets/age_recipient` — chiave pubblica usata dal backup.

Senza age, installalo dal sito <https://age-encryption.org> e crea le due chiavi
manualmente:

```sh
age-keygen -o secrets/age.key
age-keygen -y secrets/age.key > secrets/age_recipient
chmod 600 secrets/age.key secrets/age_recipient
```

## Creare un backup

Con lo stack Compose attivo:

```sh
make backup
# equivalente a:
./deploy/backup.sh
```

Il comando usa `docker compose exec postgres pg_dump`, cifra con age e scrive:

```text
backups/msgmcp-20261202T120000Z.tar.age
backups/msgmcp-20261202T120000Z.tar.age.sha256
```

Opzioni utili:

```sh
./deploy/backup.sh --output /srv/backups --retention-days 14
./deploy/backup.sh --database-url 'postgres://...' --age-recipient 'age1...'
./deploy/backup.sh --no-secrets
```

`--no-secrets` produce un archivio con il solo database; il restore richiederà
i segreti originali.

### Schedulazione

Esempio di timer systemd (utente che può eseguire `docker compose`):

```ini
# /etc/systemd/system/msgmcp-backup.service
[Unit]
Description=msgmcp encrypted backup

[Service]
Type=oneshot
WorkingDirectory=/opt/msgmcp
ExecStart=/opt/msgmcp/deploy/backup.sh --output /srv/backups
```

```ini
# /etc/systemd/system/msgmcp-backup.timer
[Unit]
Description=Nightly msgmcp backup

[Timer]
OnCalendar=*-*-* 03:15:00
Persistent=true

[Install]
WantedBy=timers.target
```

In alternativa una riga di cron con lo stesso comando. Conserva almeno una
copia fuori dall'host e verifica periodicamente il restore.

## Ripristinare

Il database di destinazione deve esistere ed essere vuoto, a meno di `--force`.
Il comando rifiuta archivi con checksum errato o percorsi non sicuri e non
sovrascrive i segreti esistenti senza `--force`.

```sh
make restore ARCHIVE=backups/msgmcp-20261202T120000Z.tar.age
# oppure:
./deploy/restore.sh backups/msgmcp-20261202T120000Z.tar.age
```

Con un database esterno:

```sh
createdb msgmcp_restored
./deploy/restore.sh backups/msgmcp-20261202T120000Z.tar.age \
  --database-url 'postgres://msgmcp:secret@localhost:5432/msgmcp_restored?sslmode=disable' \
  --age-identity secrets/age.key \
  --migrate
```

Dopo il restore lo script stampa il conteggio di `accounts`, `chats`,
`messages`, `events` e `audit_log`. Il trigger append-only di `audit_log` viene
ripristinato insieme alla tabella.

## Prova su host pulito

Procedura da eseguire almeno una volta e dopo ogni cambio di release:

1. Predisponi un host pulito con Docker Compose e la stessa major di Postgres
   (17).
2. Copia `compose.yaml`, `compose.secrets.yaml`, `deploy/` e l'archivio da
   ripristinare. Non copiare il vecchio volume `pgdata`.
3. Ricrea i segreti che non sono nell'archivio (in particolare `age.key` non
   serve più dopo il restore, ma `POSTGRES_PASSWORD` sì):

   ```sh
   cp .env.example .env
   # imposta POSTGRES_PASSWORD e le credenziali dei connettori
   ./deploy/secrets.sh
   ```

4. Avvia solo Postgres e applica le migrazioni:

   ```sh
   docker compose up -d postgres
   docker compose run --rm migrate
   ```

5. Ripristina l'archivio:

   ```sh
   ./deploy/restore.sh /path/msgmcp-....tar.age --force --migrate
   ```

6. Avvia il resto dello stack e verifica:

   ```sh
   docker compose up -d
   curl -fsS http://127.0.0.1:8080/readyz
   ```

7. Crea un token di lettura e verifica che gli account siano presenti e
   connessi:

   ```sh
   docker compose exec gateway /msgmcp token create \
     --name restore-check --scopes messaging:read --ttl 1d
   # usa il token con list_accounts / list_chats
   ```

8. Controlla i log del gateway e dei connettori: nessun errore di
   decifratura della sessione Telegram, nessun nuovo pairing WhatsApp.

## Note

- La cache media (`media` volume) è un LRU usa-e-getta e non è inclusa nel
  backup del database. Se la durabilità dei media è un requisito, snapshot del
  volume `media` separatamente, con la stessa cifratura.
- Il dump è compatibile con la stessa major di Postgres. Usa `postgres:17` o il
  client 17 (`pg_dump`/`pg_restore`).
- Dopo un ripristino su un host diverso, ruota i token statici e valuta la
  revoca delle sessioni dai dispositivi collegati.
- Se l'archivio o la chiave age sono compromessi, considera compromesse anche
  le sessioni dei connettori: revoca e ri-esegui login/pairing.
