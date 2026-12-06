package fake

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

type historyStream struct {
	grpc.ServerStream
	responses []*connectorv1.FetchHistoryResponse
}

func (s *historyStream) Send(response *connectorv1.FetchHistoryResponse) error {
	s.responses = append(s.responses, response)
	return nil
}

func TestDescribe(t *testing.T) {
	server := New()
	response, err := server.Describe(context.Background(), &connectorv1.DescribeRequest{})
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	account := response.GetAccount()
	if account.GetAccountId() != AccountID || account.GetStatus() != connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED {
		t.Fatalf("unexpected account: %+v", account)
	}
	if !account.GetCapabilities().GetHistoryFetch() {
		t.Fatal("history_fetch capability is false")
	}
}

func TestListChatsFiltersAndPagination(t *testing.T) {
	server := New()
	first, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: AccountID, PageSize: 2})
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(first.GetChats()) != 2 || first.GetNextPageToken() == "" {
		t.Fatalf("first page: %d chats, next=%q", len(first.GetChats()), first.GetNextPageToken())
	}
	second, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{
		AccountId: AccountID,
		PageSize:  2,
		PageToken: first.GetNextPageToken(),
	})
	if err != nil {
		t.Fatalf("ListChats page 2: %v", err)
	}
	if len(second.GetChats()) != 1 || second.GetNextPageToken() != "" {
		t.Fatalf("second page: %d chats, next=%q", len(second.GetChats()), second.GetNextPageToken())
	}
	if first.GetChats()[0].GetId() == second.GetChats()[0].GetId() {
		t.Fatal("pages overlap")
	}

	group, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: AccountID, Kind: connectorv1.ChatKind_CHAT_KIND_GROUP})
	if err != nil {
		t.Fatalf("ListChats group: %v", err)
	}
	if len(group.GetChats()) != 1 || group.GetChats()[0].GetId() != teamChatID {
		t.Fatalf("group filter returned %+v", group.GetChats())
	}

	query, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: AccountID, Query: "team"})
	if err != nil {
		t.Fatalf("ListChats query: %v", err)
	}
	if len(query.GetChats()) != 1 || query.GetChats()[0].GetId() != teamChatID {
		t.Fatalf("query filter returned %+v", query.GetChats())
	}

	unread, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: AccountID, UnreadOnly: true})
	if err != nil {
		t.Fatalf("ListChats unread: %v", err)
	}
	if len(unread.GetChats()) != 2 {
		t.Fatalf("unread filter returned %d chats, want 2", len(unread.GetChats()))
	}

	if _, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: "missing", PageSize: 2}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing account code = %v, want NotFound", status.Code(err))
	}
	if _, err := server.ListChats(context.Background(), &connectorv1.ListChatsRequest{AccountId: AccountID, PageToken: "bad"}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad token code = %v, want InvalidArgument", status.Code(err))
	}
}

func TestGetChat(t *testing.T) {
	server := New()
	response, err := server.GetChat(context.Background(), &connectorv1.GetChatRequest{ChatId: aliceChatID})
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	details := response.GetDetails()
	if details.GetChat().GetId() != aliceChatID || len(details.GetParticipants()) != 2 {
		t.Fatalf("details = %+v", details)
	}
	if _, err := server.GetChat(context.Background(), &connectorv1.GetChatRequest{ChatId: "missing"}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing chat code = %v, want NotFound", status.Code(err))
	}
}

func TestFetchHistoryPaginationAndOrder(t *testing.T) {
	server := New()
	stream := &historyStream{}
	err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: aliceChatID, PageSize: 100}, stream)
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(stream.responses) != 100 {
		t.Fatalf("page length = %d, want 100", len(stream.responses))
	}
	last := stream.responses[len(stream.responses)-1]
	if last.GetNextPageToken() == "" {
		t.Fatal("last response has no next page token")
	}
	if first, second := stream.responses[0].GetMessage(), stream.responses[1].GetMessage(); !first.GetTimestamp().AsTime().After(second.GetTimestamp().AsTime()) {
		t.Fatal("messages are not newest first")
	}
	if stream.responses[0].GetNextPageToken() != "" {
		t.Fatal("non-last response unexpectedly carries a page token")
	}

	second := &historyStream{}
	err = server.FetchHistory(&connectorv1.FetchHistoryRequest{
		ChatId:    aliceChatID,
		PageSize:  100,
		PageToken: last.GetNextPageToken(),
	}, second)
	if err != nil {
		t.Fatalf("FetchHistory page 2: %v", err)
	}
	if len(second.responses) != 30 {
		t.Fatalf("second page length = %d, want 30", len(second.responses))
	}
	if second.responses[len(second.responses)-1].GetNextPageToken() != "" {
		t.Fatal("final page carries a next page token")
	}

	if err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: "missing"}, &historyStream{}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing chat code = %v, want NotFound", status.Code(err))
	}
	if err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: aliceChatID, PageToken: "bad"}, &historyStream{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("bad token code = %v, want InvalidArgument", status.Code(err))
	}
}

func TestFetchHistoryTimeFilters(t *testing.T) {
	server := New()
	all := &historyStream{}
	if err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: aliceChatID, PageSize: 100}, all); err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	cutoff := all.responses[50].GetMessage().GetTimestamp()

	older := &historyStream{}
	if err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: aliceChatID, PageSize: 100, Before: cutoff}, older); err != nil {
		t.Fatalf("FetchHistory before: %v", err)
	}
	for _, response := range older.responses {
		if !response.GetMessage().GetTimestamp().AsTime().Before(cutoff.AsTime()) {
			t.Fatalf("before filter returned %s", response.GetMessage().GetTimestamp().AsTime())
		}
	}

	newer := &historyStream{}
	if err := server.FetchHistory(&connectorv1.FetchHistoryRequest{ChatId: aliceChatID, PageSize: 100, After: cutoff}, newer); err != nil {
		t.Fatalf("FetchHistory after: %v", err)
	}
	for _, response := range newer.responses {
		if !response.GetMessage().GetTimestamp().AsTime().After(cutoff.AsTime()) {
			t.Fatalf("after filter returned %s", response.GetMessage().GetTimestamp().AsTime())
		}
	}
}

type downloadStream struct {
	grpc.ServerStream
	ctx    context.Context
	chunks []*connectorv1.DownloadMediaResponse
}

func (s *downloadStream) Context() context.Context { return s.ctx }
func (s *downloadStream) Send(response *connectorv1.DownloadMediaResponse) error {
	s.chunks = append(s.chunks, response)
	return nil
}

type eventStream struct {
	grpc.ServerStream
	ctx    context.Context
	events chan *connectorv1.Event
}

func (s *eventStream) Context() context.Context { return s.ctx }
func (s *eventStream) Send(response *connectorv1.StreamEventsResponse) error {
	select {
	case s.events <- response.GetEvent():
	case <-s.ctx.Done():
	}
	return nil
}

func TestStreamEventsAndAck(t *testing.T) {
	server := New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &eventStream{ctx: ctx, events: make(chan *connectorv1.Event, 4)}
	done := make(chan error, 1)
	go func() {
		done <- server.StreamEvents(&connectorv1.StreamEventsRequest{MaxBatch: 2}, stream)
	}()
	var first, second *connectorv1.Event
	select {
	case first = <-stream.events:
	case <-time.After(2 * time.Second):
		t.Fatal("no first event")
	}
	select {
	case second = <-stream.events:
	case <-time.After(2 * time.Second):
		t.Fatal("no second event")
	}
	if first.GetSeq() == 0 || second.GetSeq() <= first.GetSeq() {
		t.Fatalf("event sequence = %d, %d", first.GetSeq(), second.GetSeq())
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StreamEvents: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StreamEvents did not stop")
	}
	if _, err := server.AckEvents(context.Background(), &connectorv1.AckEventsRequest{UpToSeq: second.GetSeq()}); err != nil {
		t.Fatalf("AckEvents: %v", err)
	}
}

func TestDownloadMediaAndContacts(t *testing.T) {
	server := New()
	contacts, err := server.ListContacts(context.Background(), &connectorv1.ListContactsRequest{PageSize: 2})
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	if len(contacts.GetContacts()) != 2 || contacts.GetNextPageToken() == "" {
		t.Fatalf("contacts = %+v", contacts)
	}
	mediaID := aliceChatID + "#alice-m0010#media"
	stream := &downloadStream{ctx: context.Background()}
	if err := server.DownloadMedia(&connectorv1.DownloadMediaRequest{MediaRef: &connectorv1.MediaRef{MediaId: mediaID}}, stream); err != nil {
		t.Fatalf("DownloadMedia: %v", err)
	}
	if len(stream.chunks) != 1 || len(stream.chunks[0].GetData()) == 0 || stream.chunks[0].GetMimeType() != "image/jpeg" {
		t.Fatalf("download chunks = %+v", stream.chunks)
	}
	if err := server.DownloadMedia(&connectorv1.DownloadMediaRequest{MediaRef: &connectorv1.MediaRef{MediaId: "missing#media"}}, &downloadStream{ctx: context.Background()}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing media code = %v", status.Code(err))
	}
}

func TestSendMediaEmitsEvent(t *testing.T) {
	server := New()
	response, err := server.Send(context.Background(), &connectorv1.SendRequest{
		AccountId:      AccountID,
		ChatId:         aliceChatID,
		IdempotencyKey: "media-key",
		Content: &connectorv1.SendRequest_Media{Media: &connectorv1.MediaContent{
			Kind:     connectorv1.MessageKind_MESSAGE_KIND_DOCUMENT,
			Data:     []byte("document"),
			MimeType: "text/plain",
			FileName: "note.txt",
			Caption:  "caption",
		}},
	})
	if err != nil {
		t.Fatalf("Send media: %v", err)
	}
	if response.GetResult().GetMessageId() == "" {
		t.Fatalf("result = %+v", response.GetResult())
	}
	stream := &downloadStream{ctx: context.Background()}
	if err := server.DownloadMedia(&connectorv1.DownloadMediaRequest{MediaRef: &connectorv1.MediaRef{
		MediaId: aliceChatID + "#sent-0131#media",
	}}, stream); err != nil {
		t.Fatalf("download sent media: %v", err)
	}
	if len(stream.chunks) == 0 || string(stream.chunks[0].GetData()) != "document" {
		t.Fatalf("sent media chunks = %+v", stream.chunks)
	}
}
