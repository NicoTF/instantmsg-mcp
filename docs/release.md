# Release e versioning

La release v1.0.0 è prodotta da `.github/workflows/release.yml` al push di un
tag `v*.*.*`. Il workflow esegue i test, compila i binari per Linux e macOS
(amd64/arm64), costruisce e pubblica l'immagine multi-arch su GHCR, genera
checksum e SBOM e firma con cosign in modalità keyless. L'immagine di ogni
architettura è costruita in un job separato e in parallelo (cross-compilazione
Go, senza emulazione); i digest vengono poi uniti in un unico manifest
multi-arch, che è quello firmato con cosign.

## Creare una release

1. Verifica che `main` sia verde e che `PLAN.md`/`README.md` descrivano la
   versione.
2. Crea e pusha il tag:

   ```sh
   git tag -a v1.0.0 -m "msgmcp v1.0.0"
   git push origin v1.0.0
   ```

3. Il workflow crea la release GitHub con:
   - archivi `msgmcp_<version>_<os>_<arch>.tar.gz`;
   - `checksums.txt`, `checksums.txt.sig`, `checksums.txt.pem`;
   - SBOM per ogni archivio;
   - immagine `ghcr.io/<owner>/<repo>:<version>`, `:<minor>` e `:latest`, con
     SBOM e provenance attestations.

Il repository deve avere `id-token: write` (per cosign keyless) e
`packages: write`; il workflow li dichiara già. Se il package GHCR è privato,
rendilo pubblico o documenta le credenziali per il pull.

### Esecuzione manuale

Il workflow si può avviare anche a mano (Actions → Release → *Run workflow*,
oppure `gh workflow run release.yml -f tag=v1.0.1`) indicando un tag
`vX.Y.Z` già esistente: il codice viene preso dal tag, mentre il file del
workflow è quello del branch scelto. Utile per ripubblicare un tag la cui
release è fallita, senza ricrearlo. Se la release GitHub del tag esiste già,
eliminala prima di rilanciare.

## Verificare l'immagine

```sh
docker buildx imagetools inspect ghcr.io/nicotf/instantmsg-mcp:1.0.0
cosign verify ghcr.io/nicotf/instantmsg-mcp:1.0.0 \
  --certificate-identity-regexp 'https://github.com/NicoTF/instantmsg-mcp/.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

(Usa l'owner/URL esatti del repository; il comando è solo un esempio.)

## Verificare i binari

```sh
sha256sum -c checksums.txt
cosign verify-blob checksums.txt \
  --signature checksums.txt.sig \
  --certificate checksums.txt.pem \
  --certificate-identity-regexp 'https://github.com/NicoTF/instantmsg-mcp/.*' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Su macOS usa `shasum -a 256 -c checksums.txt`.

## Build locale

```sh
make release-check     # build 1.0.0 e stampa msgmcp version
make build VERSION=1.0.0
make docker-build IMAGE=msgmcp:1.0.0
```

## Versioning

- `vMAJOR.MINOR.PATCH`; la v1 mantiene il contratto gRPC `v0` additivo e la
  superficie MCP stabile.
- Una modifica non-breaking al `.proto` può entrare in una minor; una modifica
  breaking richiede una nuova directory `proto/connector/vN` e una major.
- Il binario espone `msgmcp version`; `msgmcp_build_info` espone
  `version`/`commit` in Prometheus.

## Rollback

1. Riesegui il deploy con il tag precedente:
   `MSGMCP_IMAGE=ghcr.io/<owner>/<repo>:<versione-precedente> docker compose up -d`.
2. Se la release ha introdotto una migrazione incompatibile, ripristina il
   backup precedente con [backup.md](backup.md); le migrazioni non hanno
   rollback automatico in produzione.
3. Conserva i log e `audit_log` per l'analisi.
