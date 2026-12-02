# OAuth 2.1, Protected Resource Metadata e CIMD

`msgmcp` è un **resource server** OAuth 2.1: non emette token e non gestisce
login. L'authorization server (AS) è esterno e i client MCP ottengono un JWT che
il gateway valida a ogni richiesta. Questo documento spiega l'integrazione e la
verifica; la checklist operativa è in [SECURITY.md](../SECURITY.md).

## Flusso

```
client MCP ──(1) CIMD: client_id = URL HTTPS──▶ authorization server
    │                                              │
    │◀──────────── JWT access token ───────────────┘
    │
    └──(2) Authorization: Bearer <JWT>──▶ msgmcp gateway
                                           ├─ PRM pubblica (RFC 9728)
                                           ├─ JWKS dell'AS (cache)
                                           └─ policy / audit / connettori
```

1. Il client si registra presso l'AS. Con MCP 2026-07-28 la Dynamic Client
   Registration è deprecata: il client usa un **Client ID Metadata Document**
   (CIMD), cioè un URL HTTPS che l'AS recupera per leggere i metadati del client.
   L'AS deve dichiarare `client_id_metadata_document_supported: true`.
2. Il gateway pubblica `/.well-known/oauth-protected-resource` con il `resource`
   (l'audience attesa), gli `authorization_servers` e gli scope supportati. Il
   client scopre così quale AS usare.

Il gateway resta stateless: nessuna sessione OAuth, nessun cookie, nessuna
`Mcp-Session-Id`.

## Configurazione del gateway

```yaml
gateway:
  public_url: https://msgmcp.example.com
oauth:
  issuer: https://auth.example.com/realms/msgmcp
  # audience: default = gateway.public_url
  # jwks_url: opzionale; altrimenti scoperto da /.well-known/oauth-authorization-server
  algorithms: [RS256, ES256, EdDSA]
  clock_skew: 30s
  allow_static_tokens: false
```

Variabili equivalenti: `MSGMCP_OAUTH_ISSUER`, `MSGMCP_OAUTH_AUDIENCE`,
`MSGMCP_OAUTH_JWKS_URL`, `MSGMCP_OAUTH_ALGORITHMS`, `MSGMCP_OAUTH_CLOCK_SKEW`,
`MSGMCP_OAUTH_ALLOW_STATIC_TOKENS`.

Regole:

- `MCP_PUBLIC_URL`/`gateway.public_url` deve coincidere con l'URL esterno. È
  l'audience (`aud`) che i client devono richiedere come resource indicator
  RFC 8707 e il `resource` della PRM.
- L'issuer deve essere HTTPS (HTTP è ammesso solo su loopback in sviluppo).
- Sono accettati solo algoritmi asimmetrici: `RS*`, `PS*`, `ES*`, `EdDSA`.
  `none` e HMAC sono rifiutati.
- Con `allow_static_tokens: true` i token `msgmcp_...` continuano a funzionare;
  con `false` solo i JWT sono accettati.

## Claim attesi

| Claim | Uso |
| --- | --- |
| `iss` | deve coincidere con `oauth.issuer` (slash finale tollerato) |
| `aud` | deve contenere l'audience configurata; stringa o array |
| `exp` | obbligatorio |
| `nbf` / `iat` | validati con `clock_skew` |
| `sub` | identità usata nell'audit; fallback `client_id` |
| `client_id` | registrato in `TokenInfo.Extra` |
| `scope` | stringa separata da spazi, oppure `scp` come stringa/array |

Solo gli scope noti (`messaging:read`, `messaging:send`, `media:read`, `admin`)
sono esposti al gateway; un token senza almeno uno scope noto viene rifiutato.
L'AS deve emettere esattamente questi valori.

## Integrazione con l'authorization server

Non esiste una configurazione specifica per prodotto: servono discovery RFC 8414
(o OIDC), JWKS raggiungibile, PKCE per i client e CIMD. Indicazioni pratiche:

- **Keycloak**: crea un realm/client pubblico con PKCE; abilita il supporto ai
  Client ID Metadata Documents se disponibile nella versione in uso; imposta
  l'audience del resource server sull'URL pubblico di msgmcp (client scope o
  mapper `aud`).
- **Authentik**: provider OAuth2/OIDC con client pubblico e PKCE; verifica il
  flag CIMD nei metadata; mappa gli scope richiesti e l'audience.
- **Zitadel**: applicazione API/OIDC con audience dedicata; abilita CIMD se
  previsto dalla versione; gli scope personalizzati vanno creati con i nomi
  esatti usati dal gateway.

Non fidarti della documentazione del prodotto: verifica i metadata reali con:

```sh
bin/msgmcp oauth check --issuer https://auth.example.com/realms/msgmcp
```

Il comando stampa `issuer`, `jwks_uri`, numero di chiavi, metodi PKCE, scope
dichiarati e `cimd`. Esce con codice 1 se il metadata non è raggiungibile, se
l'issuer non coincide, se il JWKS non è caricabile o se CIMD non è dichiarato.
`--skip-cimd-check` sorvola solo sull'ultimo punto.

## Verifica end-to-end

1. `msgmcp oauth check` verde.
2. Ottieni un JWT dall'AS con `aud` = URL pubblico e scope `messaging:read`.
3. `curl -H "Authorization: Bearer <JWT>" https://msgmcp.example.com/mcp` con una
   richiesta MCP valida: deve rispondere, non `401`.
4. Senza token: `401` con `WWW-Authenticate` che contiene
   `resource_metadata="https://msgmcp.example.com/.well-known/oauth-protected-resource"`.
5. Con un token per un'altra audience: `401`.
6. Con un token senza `messaging:send`, `send_message` risponde
   `permission_denied` strutturato.

## Troubleshooting

| Sintomo | Causa probabile |
| --- | --- |
| `401` con token valido | `aud` diversa da `public_url`, issuer non coincidente, `exp`/`nbf` fuori skew |
| `500` su richieste autenticate | JWKS irraggiungibile o metadata dell'AS non aggiornati |
| `oauth check` fallisce su CIMD | l'AS non dichiara `client_id_metadata_document_supported`; aggiorna l'AS o usa `--skip-cimd-check` consapevolmente |
| `oauth check` fallisce su PKCE | l'AS non dichiara `code_challenge_methods_supported` |
| `403`/`permission_denied` sui tool | token senza lo scope richiesto |
| PRM non raggiungibile dal client | il reverse proxy non inoltra `/.well-known/oauth-protected-resource*` |

## Token statici

I token statici restano utili per script e client che non supportano OAuth:

```sh
bin/msgmcp token create --name agent --scopes messaging:read,messaging:send --ttl 90d
```

Non sono un'alternativa equivalente a OAuth: non hanno refresh, non sono
revocabili dall'AS e vanno ruotati a mano. In produzione valuta
`oauth.allow_static_tokens: false`.
