package telegram

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	gotd "github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgtest"
	"github.com/gotd/td/tgtest/cluster"
	"github.com/gotd/td/transport"
	"google.golang.org/grpc"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/telegram/store"
	"github.com/NicoTF/instantmsg-mcp/internal/db"
	"github.com/NicoTF/instantmsg-mcp/internal/dbtest"
)

const (
	tgtestDC     = 2
	tgtestUser   = 7
	tgtestFriend = 42
	tgtestPhone  = "+15550001234"
	tgtestCode   = "12345"
)

type tgFakeServer struct {
	mu      sync.Mutex
	session tgtest.Session
	srv     *tgtest.Server
	account *tg.User
	friend  *tg.User
}

func newTGFakeServer() *tgFakeServer {
	account := &tg.User{ID: tgtestUser, Self: true, AccessHash: 1, FirstName: "me"}
	account.SetFlags()
	friend := &tg.User{ID: tgtestFriend, AccessHash: 7, FirstName: "Alice", Contact: true}
	friend.SetFlags()
	return &tgFakeServer{account: account, friend: friend}
}

func (s *tgFakeServer) register(dispatcher *tgtest.Dispatcher) {
	handle := func(id uint32, f func(*tgtest.Server, *tgtest.Request) error) {
		dispatcher.HandleFunc(id, func(server *tgtest.Server, req *tgtest.Request) error {
			s.mu.Lock()
			s.srv, s.session = server, req.Session
			s.mu.Unlock()
			return f(server, req)
		})
	}
	handle(tg.UsersGetUsersRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		var request tg.UsersGetUsersRequest
		if err := request.Decode(req.Buf); err != nil {
			return err
		}
		users := make([]tg.UserClass, 0, len(request.ID))
		for _, input := range request.ID {
			switch value := input.(type) {
			case *tg.InputUserSelf:
				users = append(users, s.account)
			case *tg.InputUser:
				if value.UserID == tgtestFriend {
					users = append(users, s.friend)
				} else {
					users = append(users, s.account)
				}
			default:
				users = append(users, s.account)
			}
		}
		encoded := make([]bin.Encoder, 0, len(users))
		for _, value := range users {
			encoded = append(encoded, value)
		}
		return server.SendVector(req, encoded...)
	})
	handle(tg.AuthSendCodeRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.AuthSentCode{
			Type:          &tg.AuthSentCodeTypeApp{Length: len(tgtestCode)},
			PhoneCodeHash: "hash",
		})
	})
	handle(tg.AuthSignInRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		var request tg.AuthSignInRequest
		if err := request.Decode(req.Buf); err != nil {
			return err
		}
		if code, _ := request.GetPhoneCode(); code != tgtestCode {
			return server.SendErr(req, tgerr.New(400, tg.ErrPhoneCodeInvalid))
		}
		return server.SendResult(req, &tg.AuthAuthorization{User: s.account})
	})
	handle(tg.UpdatesGetStateRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.UpdatesState{Pts: 0, Date: 1})
	})
	handle(tg.UpdatesGetDifferenceRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.UpdatesDifferenceEmpty{Date: 1})
	})
	handle(tg.MessagesGetDialogsRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.MessagesDialogsSlice{
			Count: 1,
			Dialogs: []tg.DialogClass{&tg.Dialog{
				Peer:        &tg.PeerUser{UserID: tgtestFriend},
				TopMessage:  1,
				UnreadCount: 1,
			}},
			Messages: []tg.MessageClass{&tg.Message{
				ID:      1,
				PeerID:  &tg.PeerUser{UserID: tgtestFriend},
				FromID:  &tg.PeerUser{UserID: tgtestFriend},
				Date:    100,
				Message: "hello",
			}},
			Users: []tg.UserClass{s.friend},
		})
	})
	handle(tg.MessagesGetHistoryRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.MessagesMessages{
			Messages: []tg.MessageClass{&tg.Message{
				ID:      1,
				PeerID:  &tg.PeerUser{UserID: tgtestFriend},
				FromID:  &tg.PeerUser{UserID: tgtestFriend},
				Date:    100,
				Message: "hello",
			}},
			Users: []tg.UserClass{s.friend},
		})
	})
	handle(tg.MessagesSendMessageRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		var request tg.MessagesSendMessageRequest
		if err := request.Decode(req.Buf); err != nil {
			return err
		}
		sent := &tg.Message{
			ID:      2,
			PeerID:  &tg.PeerUser{UserID: tgtestFriend},
			FromID:  &tg.PeerUser{UserID: tgtestUser},
			Out:     true,
			Date:    101,
			Message: request.Message,
		}
		sent.SetFlags()
		return server.SendResult(req, &tg.Updates{
			Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: sent, Pts: 1, PtsCount: 1}},
			Users:   []tg.UserClass{s.account, s.friend},
			Date:    1,
		})
	})
	handle(tg.MessagesReadHistoryRequestTypeID, func(server *tgtest.Server, req *tgtest.Request) error {
		return server.SendResult(req, &tg.MessagesAffectedMessages{Pts: 1, PtsCount: 1})
	})
}

type testEventStream struct {
	grpc.ServerStream
	ctx  context.Context
	send func(*connectorv1.Event) error
}

func (s *testEventStream) Context() context.Context { return s.ctx }
func (s *testEventStream) Send(response *connectorv1.StreamEventsResponse) error {
	return s.send(response.GetEvent())
}

type testHistoryStream struct {
	grpc.ServerStream
	ctx       context.Context
	responses []*connectorv1.FetchHistoryResponse
}

func (s *testHistoryStream) Context() context.Context { return s.ctx }

func (s *testHistoryStream) Send(response *connectorv1.FetchHistoryResponse) error {
	s.responses = append(s.responses, response)
	return nil
}

func TestTelegramTGTestEndToEnd(t *testing.T) {
	dsn := os.Getenv("MSGMCP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set MSGMCP_TEST_DATABASE_URL to run the Telegram tgtest integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dbtest.Lock(t, dsn)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := db.Migrate(ctx, dsn, logger); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE accounts CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	c := cluster.NewCluster(cluster.Options{Protocol: transport.Intermediate})
	fake := newTGFakeServer()
	fake.register(c.Dispatch(tgtestDC, "dc"))
	go func() { _ = c.Up(ctx) }()
	select {
	case <-c.Ready():
	case <-ctx.Done():
		t.Fatalf("cluster not ready: %v", ctx.Err())
	}

	st := store.New(pool, "tg:test")
	if err := st.EnsureAccount(ctx); err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	cfg := Config{
		AccountID:          "tg:test",
		Mode:               "user",
		APIID:              1,
		APIHash:            "hash",
		SessionKey:         make([]byte, 32),
		MaxFloodWait:       30 * time.Second,
		RateLimitPerSecond: 100,
		RateLimitBurst:     100,
		ClientOptions: gotd.Options{
			PublicKeys: c.Keys(),
			Resolver:   c.Resolver(),
			DCList:     c.List(),
			DC:         tgtestDC,
		},
	}
	runtime, err := NewRuntime(cfg, st, logger, nil)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	code := auth.CodeAuthenticatorFunc(func(context.Context, *tg.AuthSentCode) (string, error) { return tgtestCode, nil })
	if err := runtime.Start(ctx, userPhone(tgtestPhone, code)); err != nil {
		t.Fatalf("runtime.Start: %v", err)
	}
	t.Cleanup(func() { _ = runtime.Close() })

	service := NewService("tg:test", "user", []string{"tg:test:user:42"}, runtime, logger)
	describe, err := service.Describe(ctx, &connectorv1.DescribeRequest{})
	if err != nil || describe.GetAccount().GetStatus() != connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
		t.Fatalf("Describe = %+v, %v", describe, err)
	}
	chats, err := service.ListChats(ctx, &connectorv1.ListChatsRequest{AccountId: "tg:test", PageSize: 10})
	if err != nil || len(chats.GetChats()) != 1 {
		t.Fatalf("ListChats = %+v, %v", chats, err)
	}
	if chats.GetChats()[0].GetId() != "tg:test:user:42" {
		t.Fatalf("chat = %+v", chats.GetChats()[0])
	}
	history := &testHistoryStream{ctx: ctx}
	if err := service.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: "tg:test:user:42", PageSize: 10}, history); err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(history.responses) != 1 || history.responses[0].GetMessage().GetText() != "hello" {
		t.Fatalf("history = %+v", history.responses)
	}
	sent, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      "tg:test",
		ChatId:         "tg:test:user:42",
		IdempotencyKey: "key-1",
		Content: &connectorv1.SendRequest_Text{
			Text: &connectorv1.TextContent{Body: "**bold** reply", Formatting: connectorv1.Formatting_FORMATTING_MARKDOWN},
		},
	})
	if err != nil || sent.GetResult().GetNativeId() != "2" {
		t.Fatalf("Send = %+v, %v", sent, err)
	}
	if again, err := service.Send(ctx, &connectorv1.SendRequest{
		AccountId:      "tg:test",
		ChatId:         "tg:test:user:42",
		IdempotencyKey: "key-1",
		Content:        &connectorv1.SendRequest_Text{Text: &connectorv1.TextContent{Body: "different"}},
	}); err != nil || again.GetResult().GetNativeId() != "2" {
		t.Fatalf("idempotent Send = %+v, %v", again, err)
	}
	if _, err := service.MarkRead(ctx, &connectorv1.MarkReadRequest{ChatId: "tg:test:user:42"}); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}

	if err := st.Outbox().Append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		Payload: &connectorv1.Event_MessageNew{MessageNew: &connectorv1.Message{
			Id: "tg:test:user:42#3", ChatId: "tg:test:user:42", Text: "incoming",
		}},
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()
	var events []*connectorv1.Event
	stream := &testEventStream{ctx: streamCtx, send: func(event *connectorv1.Event) error {
		events = append(events, event)
		streamCancel()
		return nil
	}}
	if err := service.StreamEvents(&connectorv1.StreamEventsRequest{FromSeq: 0, MaxBatch: 10}, stream); err != nil {
		t.Fatalf("StreamEvents: %v", err)
	}
	if len(events) == 0 || events[0].GetType() != connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW {
		t.Fatalf("events = %+v", events)
	}
	if _, err := service.AckEvents(ctx, &connectorv1.AckEventsRequest{UpToSeq: events[len(events)-1].GetSeq()}); err != nil {
		t.Fatalf("AckEvents: %v", err)
	}
}

func userPhone(phone string, code auth.CodeAuthenticator) user.Authenticator {
	return user.Phone(auth.Constant(phone, "", code), auth.SendCodeOptions{})
}
