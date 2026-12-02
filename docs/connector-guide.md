# Guida per scrivere un connettore

Un connettore è un processo separato che parla al gateway solo attraverso
`ConnectorService` in `proto/connector/v1`. Può essere scritto in Go con
`pkg/connectorsdk` oppure in qualsiasi linguaggio che generi il client gRPC dal
`.proto`. Il gateway non conosce WhatsApp o Telegram: conosce solo il contratto.

## Contratto

`proto/connector/v1/connector.proto` definisce:

| RPC | Scopo |
| --- | --- |
| `Describe` | account, stato, display name e capability |
| `ListChats` / `GetChat` | elenco e dettagli chat, con filtri e pagina |
| `ListContacts` | indice contatti per la ricerca |
| `FetchHistory` | stream di messaggi di una chat |
| `Send` | invio testo o media, idempotente |
| `MarkRead` | aggiornamento dei receipt di lettura |
| `DownloadMedia` | stream di chunk media |
| `StreamEvents` | eventi in uscita, at-least-once, da una sequenza |
| `AckEvents` | conferma di consegna degli eventi |

Gli id sono opachi: `<connettore>:<account>:<id nativo>`, per esempio
`tg:personal:user:123456789`. Il connettore li produce e li interpreta; il
gateway e l'agente li ripassano senza decodificarli.

## Regole di comportamento

1. **Capability esplicite.** `Describe` dichiara solo ciò che il connettore sa
   fare (`history_fetch`, `edit`, `delete_for_all`, `reactions`,
   `read_receipts`, `typing`, `max_upload_mb`, `formatting`). Se una richiesta
   non è supportata rispondi con `FailedPrecondition` e
   `google.rpc.ErrorInfo{Reason: "CAPABILITY_UNSUPPORTED"}`, mai con un errore
   opaco.
2. **Idempotenza.** `Send` riceve una `idempotency_key` stabile tra i retry.
   Persistila insieme all'esito e restituisci lo stesso `message_id` a un
   secondo invio con la stessa chiave. La finestra consigliata è 24 ore.
3. **Eventi at-least-once.** `StreamEvents` riparte da `from_seq`; gli eventi
   hanno `seq` crescente e `created_at`. Dopo il commit dell'outbox puoi
   consegnare di nuovo un evento in caso di crash; `events.source_seq` rende
   l'ingestione idempotente. `AckEvents` conferma fino a una sequenza.
4. **Nessun testo negli errori.** Le risposte gRPC non devono contenere testo
   di messaggi, titoli, token o dati di piattaforma non fidati. Usa codici
   stabili e `RetryInfo` per il backoff (`ResourceExhausted` con
   `RetryDelay`).
5. **Allowlist.** Il connettore applica la propria allowlist di destinatari:
   è il secondo strato dopo la policy del gateway, non l'unico. Una allowlist
   vuota significa "nessun limite" solo se il deployment lo accetta
   esplicitamente; documenta la scelta nei log di avvio.
6. **Media.** `DownloadMedia` restituisce chunk con i metadati (`mime_type`,
   `file_name`, `size_bytes`) sul primo messaggio; rispetta i limiti di
   dimensione. `Send` accetta media base64 e non deve eseguire né interpretare
   i byte.
7. **Tracce.** Propaga il contesto W3C. In Go usa i server/client handler
   `otelgrpc` di `pkg/connectorsdk`; se implementi un altro linguaggio,
   estrai `traceparent`/`tracestate`/`baggage` dai metadata gRPC e crea uno
   span per RPC.
8. **Singleton per account.** Un account corrisponde a un device/sessione. Usa
   un lock (advisory lock Postgres o equivalente) per impedire due processi
   sullo stesso account; la sostituzione di sessione di WhatsApp/Telegram è
   distruttiva.

## Skeleton Go

```go
package myconnector

import (
	"context"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

type Server struct {
	connectorv1.UnimplementedConnectorServiceServer
	accountID string
	store     *Store
}

func (s *Server) Describe(context.Context, *connectorv1.DescribeRequest) (*connectorv1.DescribeResponse, error) {
	return &connectorv1.DescribeResponse{Account: &connectorv1.AccountInfo{
		AccountId: s.accountID,
		Connector: "myconnector",
		Status:    connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
		Capabilities: &connectorv1.Capabilities{
			HistoryFetch: true,
			MaxUploadMb:  50,
			Formatting:   []connectorv1.Formatting{connectorv1.Formatting_FORMATTING_MARKDOWN},
		},
	}}, nil
}

// Implementa le altre RPC rispettando ordinamento, idempotenza e
// redazione degli errori.
```

Avvio del server:

```go
listener, err := net.Listen("tcp", "0.0.0.0:9090")
if err != nil {
	return err
}
defer listener.Close()

server := connectorsdk.NewServer()
connectorsdk.Register(server, &Server{accountID: "mc:main"})
healthServer := health.NewServer()
healthpb.RegisterHealthServer(server, healthServer)
healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
return server.Serve(listener)
```

Il gateway si collega con:

```yaml
gateway:
  connectors:
    - account_id: mc:main
      address: connector-myconnector:9090
```

## Persistenza e outbox

Il gateway presume che gli eventi siano durevoli finché non ricevono
`AckEvents`. Usa una tabella outbox con `seq` monotono, escrevi nella stessa
transazione dell'update di dominio, e consegna al gateway leggendo da `seq`.
In caso di crash, riparti da `from_seq` e non perdere eventi: i duplicati sono
accettati e deduplicati dal gateway.

Per gli invii tieni una tabella `(account_id, idempotency_key)` con l'esito e
il `message_id`, così i retry dell'agente non producono doppi messaggi.

## Test

- Unit: normalizzazione eventi, mapping errori, idempotenza, allowlist,
  formattazione.
- Contratto: usa `connectorsdk.DialInProcess` e un client reale per verificare
  `Describe`, paginazione, `Send`, `StreamEvents`/`AckEvents` e i codici di
  errore.
- Integrazione: se il connettore usa Postgres, riusa il pattern
  `internal/dbtest` per serializzare i test.
- Traces: verifica che una chiamata del gateway produca uno span figlio nel
  connettore (vedi `pkg/connectorsdk/bufconn_test.go`).

## Checklist di sicurezza

- [ ] Nessuna porta pubblicata: solo la rete interna `backend`.
- [ ] Credenziali da Docker secrets o variabili d'ambiente, mai da file
      committati.
- [ ] Sessione cifrata o isolata secondo la piattaforma (vedi Telegram e
      WhatsApp).
- [ ] Allowlist di invio configurata e testata.
- [ ] Nessun testo di messaggio nei log, negli errori gRPC o nelle metriche.
- [ ] Lock singleton per account.
- [ ] Rate limit e gestione di flood wait / rate limit della piattaforma.
- [ ] `audit_log` del gateway resta l'unico audit delle scritture.
