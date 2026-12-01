// Package whatsapp implements the WhatsApp connector introduced in M3: the
// whatsmeow multi-device session in a dedicated Postgres schema, CLI pairing
// with a code or QR, event normalization into the shared outbox, an idempotent
// history-sync import, the connector gRPC service and send/mark-read support.
package whatsapp
