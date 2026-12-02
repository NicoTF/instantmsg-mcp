# Osservabilità

Il gateway e i connettori espongono metriche Prometheus e tracce OpenTelemetry.
Nessuna metrica o traccia contiene testo dei messaggi, titoli, token o
credenziali: le etichette sono limitate a dimensioni operative (account,
connettore, tool, esito, route HTTP).

## Configurazione

| Chiave | Variabile | Default | Note |
| --- | --- | --- | --- |
| `observability.metrics_listen` | `MSGMCP_OBSERVABILITY_METRICS_LISTEN` | `127.0.0.1:8081` | vuoto disabilita `/metrics` |
| `observability.otlp_endpoint` | `MSGMCP_OBSERVABILITY_OTLP_ENDPOINT` | vuoto | URL OTLP/HTTP completo, di solito `http://otel-collector:4318/v1/traces` |
| `observability.trace_sample_ratio` | `MSGMCP_OBSERVABILITY_TRACE_SAMPLE_RATIO` | `1.0` | campionamento alla radice, `0..1` |
| `observability.service_name` | `MSGMCP_OBSERVABILITY_SERVICE_NAME` | `msgmcp` | i connettori usano `<nome>-connector` |
| `observability.environment` | `MSGMCP_OBSERVABILITY_ENVIRONMENT` | `development` | attributo `deployment.environment.name` |

L'endpoint metriche non ha autenticazione: tienilo su loopback o su una rete
interna. In Compose ascolta su `0.0.0.0:8081` ma la porta non è pubblicata;
Prometheus lo raggiunge sulla rete `observability`.

Se `otlp_endpoint` è vuoto le tracce non vengono esportate, ma gli span
esistono e il contesto W3C continua a propagarsi verso i connettori. Il gateway
non fallisce se il collector è irraggiungibile: l'SDK logga l'errore e scarta i
batch.

## Metriche

| Metrica | Tipo | Etichette | Significato |
| --- | --- | --- | --- |
| `connector_connected` | gauge | `account`, `connector` | 1 se l'account è connesso |
| `messages_ingested_total` | counter | `account`, `connector` | eventi `message.new` inseriti nel read model |
| `send_total` | counter | `result` | tentativi di scrittura (`allowed`, `denied`, `error`) |
| `flood_wait_seconds` | histogram | `account`, `connector` | durate `FLOOD_WAIT` osservate dal connettore Telegram |
| `event_lag_seconds` | gauge | `account` | età dell'evento più recente ingerito |
| `tool_duration_seconds` | histogram | `tool`, `result` | latenza per chiamata MCP |
| `http_requests_total` | counter | `method`, `route`, `status` | richieste HTTP (`status` è `2xx`/`4xx`/...) |
| `http_request_duration_seconds` | histogram | `method`, `route`, `status` | latenza HTTP |
| `msgmcp_build_info` | gauge | `version`, `commit` | sempre 1 |
| `go_*`, `process_*` | standard | — | collector Go e processo |

Con un binario locale il campione è su `http://127.0.0.1:8081/metrics`. In
Compose la porta non è pubblicata: il collector o Prometheus la raggiungono
sulla rete `observability`; per verificare che risponda 200:

```sh
docker compose exec gateway /msgmcp healthcheck --url http://127.0.0.1:8081/metrics
```

## Tracce

Il flusso è:

1. il client MCP invia `traceparent` nell'header HTTP o, per la spec
   2026-07-28, nelle chiavi W3C dentro `params._meta`;
2. il gateway apre uno span server HTTP e uno span `tools/call <tool>`;
3. le chiamate gRPC verso i connettori propagano il contesto tramite
   `otelgrpc`; il connettore apre lo span della RPC;
4. l'ingester apre span `ingest.account` e `ingest.batch`;
5. `audit_log.trace_id` contiene lo stesso trace id dello span attivo.

Le chiavi `_meta` riconosciute sono `traceparent`, `tracestate` e `baggage`.
Un `traceparent` malformato viene ignorato e resta valido il parent HTTP.

Esempio di verifica manuale:

```sh
curl -fsS -X POST http://127.0.0.1:8080/mcp \
  -H 'Authorization: Bearer <token>' \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -H 'Mcp-Method: tools/call' \
  -H 'Mcp-Protocol-Version: 2026-07-28' \
  -H 'traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_accounts"}}'
```

Poi cerca `4bf92f3577b34da6a3ce929d0e0e4736` in Tempo e in `audit_log.trace_id`.

## Stack locale

```sh
docker compose -f compose.yaml -f compose.observability.yaml \
  --profile observability up -d
```

- Grafana: <http://127.0.0.1:3000> (admin / `GRAFANA_PASSWORD`, default `admin`)
- Prometheus: <http://127.0.0.1:9090>
- Tempo: interno, usato da Grafana come datasource

Il dashboard `msgmcp` include richieste e latenza HTTP, latenza per tool,
tentativi di invio, stato connettori, messaggi ingeriti, lag eventi e flood
wait. I file di provisioning sono in `deploy/observability/`.

Per usare un collector o un Prometheus esterni basta impostare
`MSGMCP_OBSERVABILITY_OTLP_ENDPOINT` e scrapare `:8081/metrics`; lo stack
incluso è opzionale.

## Troubleshooting

- **`/metrics` risponde 404**: il processo non è il gateway o
  `metrics_listen` è vuoto.
- **Nessuna traccia**: verifica `otlp_endpoint`, la raggiungibilità del
  collector e i log `opentelemetry error`; controlla anche il sample ratio.
- **Tracce senza figli gRPC**: i connettori devono condividere lo stesso
  collector e avere `observability.otlp_endpoint` configurato.
- **Cardinalità**: non aggiungere etichette con chat id, token o testo; il
  catalogo è volutamente chiuso.
