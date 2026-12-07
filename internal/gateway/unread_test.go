package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/fake"
)

const unreadAccountID = fake.AccountID

var unreadBaseTime = time.Date(2026, time.January, 15, 9, 0, 0, 0, time.UTC)

type unreadTestConnector struct {
	connectorv1.UnimplementedConnectorServiceServer

	chats         []*connectorv1.Chat
	messages      map[string][]*connectorv1.Message
	participants  map[string][]*connectorv1.Contact
	fetchErrors   map[string]error
	getChatErrors map[string]error
	nextPageToken string
}

func (c *unreadTestConnector) ListChats(_ context.Context, req *connectorv1.ListChatsRequest) (*connectorv1.ListChatsResponse, error) {
	chats := make([]*connectorv1.Chat, 0, len(c.chats))
	for _, chat := range c.chats {
		if req.GetUnreadOnly() && chat.GetUnread() <= 0 {
			continue
		}
		chats = append(chats, chat)
	}
	return &connectorv1.ListChatsResponse{Chats: chats, NextPageToken: c.nextPageToken}, nil
}

func (c *unreadTestConnector) FetchHistory(req *connectorv1.FetchHistoryRequest, stream connectorv1.ConnectorService_FetchHistoryServer) error {
	if err := c.fetchErrors[req.GetChatId()]; err != nil {
		return err
	}
	for _, message := range c.messages[req.GetChatId()] {
		if err := stream.Send(&connectorv1.FetchHistoryResponse{Message: message}); err != nil {
			return err
		}
	}
	return nil
}

func (c *unreadTestConnector) GetChat(_ context.Context, req *connectorv1.GetChatRequest) (*connectorv1.GetChatResponse, error) {
	if err := c.getChatErrors[req.GetChatId()]; err != nil {
		return nil, err
	}
	return &connectorv1.GetChatResponse{Details: &connectorv1.ChatDetails{
		Chat:         unreadChat(req.GetChatId(), connectorv1.ChatKind_CHAT_KIND_GROUP, "Group", 0, unreadBaseTime),
		Participants: c.participants[req.GetChatId()],
	}}, nil
}

func newUnreadSession(t *testing.T, connector *unreadTestConnector) *mcp.ClientSession {
	t.Helper()
	server := newGatewayHarness(t, connector, readVerifier())
	return connectMCP(t, server.URL+"/mcp", testToken, nil)
}

func unreadChat(id string, kind connectorv1.ChatKind, title string, unread int32, last time.Time) *connectorv1.Chat {
	return &connectorv1.Chat{
		Id:            id,
		AccountId:     unreadAccountID,
		Kind:          kind,
		Title:         title,
		Unread:        unread,
		LastMessageAt: timestamppb.New(last),
	}
}

func unreadMessage(chatID, nativeID, sender string, ts time.Time, direction connectorv1.Direction, kind connectorv1.MessageKind) *connectorv1.Message {
	return &connectorv1.Message{
		Id:        chatID + "#" + nativeID,
		ChatId:    chatID,
		SenderId:  sender,
		Timestamp: timestamppb.New(ts),
		Direction: direction,
		Kind:      kind,
		Text:      "fixture " + nativeID,
	}
}

func unreadMessageID(chatID, nativeID string) string {
	return chatID + "#" + nativeID
}

func assertUnreadMessageIDs(t *testing.T, messages []unreadMessageView, want []string) {
	t.Helper()
	if len(messages) != len(want) {
		t.Fatalf("messages = %d, want %d (%+v)", len(messages), len(want), messages)
	}
	for index, message := range messages {
		wantID := want[index] //nolint:gosec // bounded by the length equality check above
		if message.Message.ID != wantID {
			t.Fatalf("message %d id = %q, want %q", index, message.Message.ID, wantID)
		}
		if message.Message.Direction != directionIncoming {
			t.Fatalf("message %d direction = %q, want incoming", index, message.Message.Direction)
		}
	}
}

func TestMCPGetUnreadGroupsByChat(t *testing.T) {
	directID := unreadAccountID + ":alice@s.whatsapp.net"
	groupID := unreadAccountID + ":team@g.us"
	channelID := unreadAccountID + ":updates@newsletter"
	aliceID := unreadAccountID + ":alice@s.whatsapp.net"
	bobID := unreadAccountID + ":bob@s.whatsapp.net"
	carolID := unreadAccountID + ":carol@s.whatsapp.net"
	base := unreadBaseTime

	deleted := unreadMessage(directID, "d5", aliceID, base.Add(3*time.Minute),
		connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT)
	deleted.Deleted = true
	directMessages := []*connectorv1.Message{
		unreadMessage(directID, "d1", aliceID, base.Add(6*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_REACTION),
		unreadMessage(directID, "d2", unreadAccountID, base.Add(5*time.Minute),
			connectorv1.Direction_DIRECTION_OUTGOING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(directID, "d3", aliceID, base.Add(4*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(directID, "d4", aliceID, base.Add(3*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_SYSTEM),
		deleted,
		unreadMessage(directID, "d6", aliceID, base.Add(1*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
	}

	groupMessages := []*connectorv1.Message{
		unreadMessage(groupID, "g1", carolID, base.Add(10*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(groupID, "g2", bobID, base.Add(9*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_REACTION),
		unreadMessage(groupID, "g3", unreadAccountID, base.Add(8*time.Minute),
			connectorv1.Direction_DIRECTION_OUTGOING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(groupID, "g4", bobID, base.Add(7*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(groupID, "g5", bobID, base.Add(6*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
	}

	channelMessages := []*connectorv1.Message{
		unreadMessage(channelID, "c1", channelID, base.Add(12*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
		unreadMessage(channelID, "c2", channelID, base.Add(11*time.Minute),
			connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_REACTION),
	}

	connector := &unreadTestConnector{
		chats: []*connectorv1.Chat{
			unreadChat(directID, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 2, base.Add(6*time.Minute)),
			unreadChat(groupID, connectorv1.ChatKind_CHAT_KIND_GROUP, "Team", 2, base.Add(10*time.Minute)),
			unreadChat(channelID, connectorv1.ChatKind_CHAT_KIND_CHANNEL, "Updates", 1, base.Add(12*time.Minute)),
		},
		messages: map[string][]*connectorv1.Message{
			directID:  directMessages,
			groupID:   groupMessages,
			channelID: channelMessages,
		},
		participants: map[string][]*connectorv1.Contact{
			groupID: {
				{Id: bobID, AccountId: unreadAccountID, DisplayName: "Bob"},
				{Id: carolID, AccountId: unreadAccountID, DisplayName: "Carol"},
			},
		},
	}
	session := newUnreadSession(t, connector)

	result := callTool(t, session, "get_unread", map[string]any{"account_id": unreadAccountID})
	if result.IsError {
		t.Fatalf("get_unread failed: %s", resultText(result))
	}
	output := decodeStructured[getUnreadOutput](t, result)
	if output.MoreChats {
		t.Fatal("more_chats = true, want false")
	}
	if len(output.Chats) != 3 {
		t.Fatalf("chats = %d, want 3", len(output.Chats))
	}
	byID := make(map[string]unreadChatView, len(output.Chats))
	for _, chat := range output.Chats {
		byID[chat.Chat.ID] = chat
	}

	direct := byID[directID]
	assertUnreadMessageIDs(t, direct.Messages, []string{
		unreadMessageID(directID, "d6"),
		unreadMessageID(directID, "d3"),
	})
	if direct.Truncated {
		t.Fatal("direct chat truncated = true, want false")
	}
	for _, message := range direct.Messages {
		if message.SenderName != "Alice" {
			t.Fatalf("direct sender_name = %q, want Alice", message.SenderName)
		}
	}

	group := byID[groupID]
	assertUnreadMessageIDs(t, group.Messages, []string{
		unreadMessageID(groupID, "g4"),
		unreadMessageID(groupID, "g1"),
	})
	if group.Truncated {
		t.Fatal("group chat truncated = true, want false")
	}
	if group.Messages[0].SenderName != "Bob" || group.Messages[1].SenderName != "Carol" {
		t.Fatalf("group sender names = %q, %q, want Bob, Carol", group.Messages[0].SenderName, group.Messages[1].SenderName)
	}

	channel := byID[channelID]
	assertUnreadMessageIDs(t, channel.Messages, []string{unreadMessageID(channelID, "c1")})
	if channel.Messages[0].SenderName != "Updates" {
		t.Fatalf("channel sender_name = %q, want Updates", channel.Messages[0].SenderName)
	}

	summary := resultText(result)
	if !strings.Contains(summary, "3 unread chat(s), 5 message(s)") {
		t.Fatalf("summary = %q", summary)
	}
	for _, leaked := range []string{"fixture", "Alice", "Team", "Updates", "Bob", "Carol"} {
		if strings.Contains(summary, leaked) {
			t.Fatalf("summary leaked %q: %q", leaked, summary)
		}
	}
}

func TestMCPGetUnreadTruncatedAndMoreChats(t *testing.T) {
	chatID := unreadAccountID + ":alice@s.whatsapp.net"
	base := unreadBaseTime
	connector := &unreadTestConnector{
		chats: []*connectorv1.Chat{
			unreadChat(chatID, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 3, base.Add(2*time.Minute)),
		},
		messages: map[string][]*connectorv1.Message{
			chatID: {
				unreadMessage(chatID, "m2", chatID, base.Add(2*time.Minute),
					connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
				unreadMessage(chatID, "m1", chatID, base.Add(1*time.Minute),
					connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
			},
		},
		nextPageToken: "next",
	}
	session := newUnreadSession(t, connector)

	result := callTool(t, session, "get_unread", map[string]any{"account_id": unreadAccountID})
	if result.IsError {
		t.Fatalf("get_unread failed: %s", resultText(result))
	}
	output := decodeStructured[getUnreadOutput](t, result)
	if !output.MoreChats {
		t.Fatal("more_chats = false, want true")
	}
	if len(output.Chats) != 1 || !output.Chats[0].Truncated {
		t.Fatalf("chats = %+v, want one truncated chat", output.Chats)
	}
	if summary := resultText(result); !strings.Contains(summary, "more chats available") {
		t.Fatalf("summary = %q", summary)
	}
}

func TestMCPGetUnreadFetchFailure(t *testing.T) {
	chatID := unreadAccountID + ":alice@s.whatsapp.net"
	connector := &unreadTestConnector{
		chats: []*connectorv1.Chat{
			unreadChat(chatID, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 1, unreadBaseTime),
		},
		fetchErrors: map[string]error{
			chatID: status.Error(codes.Unavailable, "down"),
		},
	}
	session := newUnreadSession(t, connector)

	assertToolError(t, callTool(t, session, "get_unread", map[string]any{"account_id": unreadAccountID}), codeUnavailable)
}

func TestMCPGetUnreadGroupNameFallback(t *testing.T) {
	groupID := unreadAccountID + ":team@g.us"
	strangerID := unreadAccountID + ":stranger@s.whatsapp.net"
	connector := &unreadTestConnector{
		chats: []*connectorv1.Chat{
			unreadChat(groupID, connectorv1.ChatKind_CHAT_KIND_GROUP, "Team", 1, unreadBaseTime),
		},
		messages: map[string][]*connectorv1.Message{
			groupID: {
				unreadMessage(groupID, "g1", strangerID, unreadBaseTime,
					connectorv1.Direction_DIRECTION_INCOMING, connectorv1.MessageKind_MESSAGE_KIND_TEXT),
			},
		},
		getChatErrors: map[string]error{
			groupID: status.Error(codes.Unavailable, "down"),
		},
	}
	session := newUnreadSession(t, connector)

	result := callTool(t, session, "get_unread", map[string]any{"account_id": unreadAccountID})
	if result.IsError {
		t.Fatalf("get_unread failed: %s", resultText(result))
	}
	output := decodeStructured[getUnreadOutput](t, result)
	if len(output.Chats) != 1 || len(output.Chats[0].Messages) != 1 {
		t.Fatalf("chats = %+v, want one message", output.Chats)
	}
	message := output.Chats[0].Messages[0]
	if message.SenderName != "" {
		t.Fatalf("sender_name = %q, want empty", message.SenderName)
	}
	if message.Message.SenderID != strangerID {
		t.Fatalf("sender_id = %q, want %q", message.Message.SenderID, strangerID)
	}
}

func TestMCPGetUnreadNoUnreadChats(t *testing.T) {
	chatID := unreadAccountID + ":alice@s.whatsapp.net"
	connector := &unreadTestConnector{
		chats: []*connectorv1.Chat{
			unreadChat(chatID, connectorv1.ChatKind_CHAT_KIND_DIRECT, "Alice", 0, unreadBaseTime),
		},
	}
	session := newUnreadSession(t, connector)

	result := callTool(t, session, "get_unread", map[string]any{"account_id": unreadAccountID})
	if result.IsError {
		t.Fatalf("get_unread failed: %s", resultText(result))
	}
	output := decodeStructured[getUnreadOutput](t, result)
	if len(output.Chats) != 0 || output.MoreChats {
		t.Fatalf("output = %+v, want empty", output)
	}
	if summary := resultText(result); summary != "0 unread chat(s), 0 message(s)" {
		t.Fatalf("summary = %q", summary)
	}
}

func TestMCPGetUnreadValidationAndScope(t *testing.T) {
	session := newUnreadSession(t, &unreadTestConnector{})
	assertToolError(t, callTool(t, session, "get_unread", map[string]any{"account_id": ""}), codeInvalidArgument)
	assertToolError(t, callTool(t, session, "get_unread", map[string]any{"account_id": "missing"}), codeNotFound)

	scopeSession := newToolSession(t, auth.ScopeSend)
	assertToolError(t, callTool(t, scopeSession, "get_unread", map[string]any{"account_id": unreadAccountID}), codePermissionDenied)
}
