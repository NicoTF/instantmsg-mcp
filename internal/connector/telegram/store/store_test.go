package store_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/session"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/persistence"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

const testAccount = "tg:test"

func testKey() []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return key
}

func setup(t *testing.T) (*pgxpool.Pool, *store.Store) {
	t.Helper()
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run Telegram store integration tests")
	}
	dbtest.Lock(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE accounts, telegram_sessions, telegram_update_states,
		telegram_channels, telegram_access_hashes, telegram_peers, telegram_peer_phones,
		telegram_peer_meta, connector_outbox, connector_event_cursors,
		connector_send_results CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	st := store.New(pool, testAccount)
	if err := st.EnsureAccount(ctx); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	return pool, st
}

func TestSetAccountStatus(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	if err := st.SetAccountStatus(ctx, "connected", "Test", map[string]any{"history_fetch": true}); err != nil {
		t.Fatalf("SetAccountStatus: %v", err)
	}
	var status, displayName string
	var capabilities []byte
	if err := pool.QueryRow(ctx, `SELECT status, display_name, capabilities FROM accounts WHERE id = $1`, testAccount).Scan(&status, &displayName, &capabilities); err != nil {
		t.Fatalf("query: %v", err)
	}
	if status != "connected" || displayName != "Test" {
		t.Fatalf("account = %q, %q", status, displayName)
	}
	if !strings.Contains(string(capabilities), "history_fetch") {
		t.Fatalf("capabilities = %s", capabilities)
	}
}

func TestSessionStorage(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	sessionStorage, err := st.Session(testKey())
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if _, err := sessionStorage.LoadSession(ctx); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("Load empty = %v, want ErrNotFound", err)
	}
	payload := []byte(`{"Version":1,"Data":{"DC":2}}`)
	if err := sessionStorage.StoreSession(ctx, payload); err != nil {
		t.Fatalf("StoreSession: %v", err)
	}
	loaded, err := sessionStorage.LoadSession(ctx)
	if err != nil || string(loaded) != string(payload) {
		t.Fatalf("LoadSession = %q, %v", loaded, err)
	}

	wrongKey := testKey()
	wrongKey[0] ^= 0xff
	wrong, err := st.Session(wrongKey)
	if err != nil {
		t.Fatalf("Session wrong key: %v", err)
	}
	if _, err := wrong.LoadSession(ctx); err == nil {
		t.Fatal("LoadSession with wrong key succeeded")
	}

	if _, err := pool.Exec(ctx, `UPDATE telegram_sessions SET ciphertext = ciphertext || '\x00' WHERE account_id = $1`, testAccount); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := sessionStorage.LoadSession(ctx); err == nil {
		t.Fatal("LoadSession with tampered ciphertext succeeded")
	}
}

func TestStateStorage(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()
	state := st.State()
	if _, found, err := state.GetState(ctx, 42); err != nil || found {
		t.Fatalf("GetState empty = found %v, err %v", found, err)
	}
	if err := state.SetPts(ctx, 42, 1); err == nil {
		t.Fatal("SetPts on missing state succeeded")
	}
	if err := state.SetState(ctx, 42, updatesState(10, 2, 100, 3)); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	got, found, err := state.GetState(ctx, 42)
	if err != nil || !found || got.Pts != 10 || got.Qts != 2 || got.Date != 100 || got.Seq != 3 {
		t.Fatalf("GetState = %+v, %v, %v", got, found, err)
	}
	if err := state.SetPts(ctx, 42, 11); err != nil {
		t.Fatalf("SetPts: %v", err)
	}
	if err := state.SetChannelPts(ctx, 42, 500, 7); err != nil {
		t.Fatalf("SetChannelPts: %v", err)
	}
	if pts, found, err := state.GetChannelPts(ctx, 42, 500); err != nil || !found || pts != 7 {
		t.Fatalf("GetChannelPts = %d, %v, %v", pts, found, err)
	}
	if err := state.SetChannelAccessHash(ctx, 42, 500, 99); err != nil {
		t.Fatalf("SetChannelAccessHash: %v", err)
	}
	if hash, found, err := state.GetChannelAccessHash(ctx, 42, 500); err != nil || !found || hash != 99 {
		t.Fatalf("GetChannelAccessHash = %d, %v, %v", hash, found, err)
	}
	if err := state.SetUserAccessHash(ctx, 42, 7, 123); err != nil {
		t.Fatalf("SetUserAccessHash: %v", err)
	}
	if hash, found, err := state.GetUserAccessHash(ctx, 42, 7); err != nil || !found || hash != 123 {
		t.Fatalf("GetUserAccessHash = %d, %v, %v", hash, found, err)
	}
	seen := 0
	if err := state.ForEachChannels(ctx, 42, func(_ context.Context, channelID int64, pts int) error {
		seen++
		if channelID != 500 || pts != 7 {
			t.Fatalf("channel = %d/%d", channelID, pts)
		}
		return nil
	}); err != nil || seen != 1 {
		t.Fatalf("ForEachChannels = %d, %v", seen, err)
	}
}

func TestPeerStorage(t *testing.T) {
	_, st := setup(t)
	ctx := context.Background()
	peers := st.Peers()
	key := peersKey("users_", 7)
	if _, found, err := peers.Find(ctx, key); err != nil || found {
		t.Fatalf("Find empty = %v, %v", found, err)
	}
	if err := peers.Save(ctx, key, peersValue(123)); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if value, found, err := peers.Find(ctx, key); err != nil || !found || value.AccessHash != 123 {
		t.Fatalf("Find = %+v, %v, %v", value, found, err)
	}
	if err := peers.SavePhone(ctx, "+39123", key); err != nil {
		t.Fatalf("SavePhone: %v", err)
	}
	if gotKey, value, found, err := peers.FindPhone(ctx, "+39123"); err != nil || !found || gotKey.ID != 7 || value.AccessHash != 123 {
		t.Fatalf("FindPhone = %+v, %+v, %v, %v", gotKey, value, found, err)
	}
	if hash, err := peers.GetContactsHash(ctx); err != nil || hash != 0 {
		t.Fatalf("GetContactsHash = %d, %v", hash, err)
	}
	if err := peers.SaveContactsHash(ctx, 77); err != nil {
		t.Fatalf("SaveContactsHash: %v", err)
	}
	if hash, err := peers.GetContactsHash(ctx); err != nil || hash != 77 {
		t.Fatalf("GetContactsHash = %d, %v", hash, err)
	}
}

func TestOutbox(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	outbox := st.Outbox()
	first := &connectorv1.Event{Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW, Payload: &connectorv1.Event_MessageNew{MessageNew: &connectorv1.Message{Id: "one"}}}
	second := &connectorv1.Event{Type: connectorv1.EventType_EVENT_TYPE_RECEIPT, Payload: &connectorv1.Event_Receipt{Receipt: &connectorv1.Receipt{ChatId: "chat"}}}
	if err := outbox.Append(ctx, first); err != nil {
		t.Fatalf("Append first: %v", err)
	}
	if err := outbox.Append(ctx, second); err != nil {
		t.Fatalf("Append second: %v", err)
	}
	if first.Seq == 0 || second.Seq <= first.Seq {
		t.Fatalf("sequences = %d, %d", first.Seq, second.Seq)
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var received []uint64
	err := outbox.Stream(streamCtx, first.Seq, 10, func(event *connectorv1.Event) error {
		received = append(received, event.GetSeq())
		if len(received) == 2 {
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if len(received) != 2 || received[0] != first.Seq || received[1] != second.Seq {
		t.Fatalf("received = %v", received)
	}
	if err := outbox.Ack(ctx, second.Seq); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM connector_outbox WHERE account_id = $1`, testAccount).Scan(&remaining); err != nil {
		t.Fatalf("count: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("remaining outbox rows = %d", remaining)
	}
	if acked, err := outbox.AckedSeq(ctx); err != nil || acked != second.Seq {
		t.Fatalf("AckedSeq = %d, %v", acked, err)
	}
}

func TestIdempotency(t *testing.T) {
	pool, st := setup(t)
	ctx := context.Background()
	idempotency := st.Idempotency()
	record := persistence.SendRecord{MessageID: "msg", NativeID: "1", SentAt: time.Now().UTC().Truncate(time.Second)}
	if _, found, err := idempotency.Lookup(ctx, "key"); err != nil || found {
		t.Fatalf("Lookup empty = %v, %v", found, err)
	}
	if err := idempotency.Store(ctx, "key", record, time.Hour); err != nil {
		t.Fatalf("Store: %v", err)
	}
	got, found, err := idempotency.Lookup(ctx, "key")
	if err != nil || !found || got.MessageID != "msg" {
		t.Fatalf("Lookup = %+v, %v, %v", got, found, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE connector_send_results SET expires_at = now() - interval '1 hour' WHERE account_id = $1`, testAccount); err != nil {
		t.Fatalf("expire: %v", err)
	}
	if _, found, err := idempotency.Lookup(ctx, "key"); err != nil || found {
		t.Fatalf("Lookup expired = %v, %v", found, err)
	}
	_ = timestamppb.Now()
}
