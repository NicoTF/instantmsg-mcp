package fake

import (
	"context"
	"testing"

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
