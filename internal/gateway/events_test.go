package gateway

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/auth"
	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

func TestMCPSearchMessagesAndContacts(t *testing.T) {
	fake := &fakeMessageStore{
		messages: []store.MessageHit{
			{Message: &connectorv1.Message{Id: "wa:demo:alice#m1", ChatId: "wa:demo:alice@s.whatsapp.net", Timestamp: timestamppb.New(time.Now()), Kind: connectorv1.MessageKind_MESSAGE_KIND_TEXT, Text: "first"}, ChatTitle: "Alice", Score: 0.9},
			{Message: &connectorv1.Message{Id: "wa:demo:alice#m2", ChatId: "wa:demo:alice@s.whatsapp.net", Timestamp: timestamppb.New(time.Now()), Kind: connectorv1.MessageKind_MESSAGE_KIND_TEXT, Text: "second"}, ChatTitle: "Alice", Score: 0.8},
		},
		contacts: []store.ContactHit{
			{Contact: &connectorv1.Contact{Id: "wa:demo:alice", DisplayName: "Alice", Phone: "+39333"}, Score: 0.7},
		},
	}
	session := newSecuritySession(t, nil, harnessOptions{messages: fake},
		"defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead)

	first := callTool(t, session, "search_messages", map[string]any{"query": "hello", "limit": 1})
	if first.IsError {
		t.Fatalf("search_messages failed: %s", resultText(first))
	}
	output := decodeStructured[searchMessagesOutput](t, first)
	if len(output.Messages) != 1 || output.NextCursor == "" || output.Messages[0].ChatTitle != "Alice" {
		t.Fatalf("first page = %+v", output)
	}
	second := callTool(t, session, "search_messages", map[string]any{"limit": 1, "cursor": output.NextCursor})
	secondOutput := decodeStructured[searchMessagesOutput](t, second)
	if len(secondOutput.Messages) != 1 || secondOutput.Messages[0].Message.ID == output.Messages[0].Message.ID {
		t.Fatalf("second page = %+v", secondOutput)
	}

	contacts := callTool(t, session, "search_contacts", map[string]any{"query": "ali"})
	if contacts.IsError {
		t.Fatalf("search_contacts failed: %s", resultText(contacts))
	}
	contactOutput := decodeStructured[searchContactsOutput](t, contacts)
	if len(contactOutput.Contacts) != 1 || contactOutput.Contacts[0].Contact.DisplayName != "Alice" {
		t.Fatalf("contacts = %+v", contactOutput)
	}
}

func TestMCPWaitForEventsCursorAndTimeout(t *testing.T) {
	fake := &fakeMessageStore{latest: 2}
	session := newSecuritySession(t, nil, harnessOptions{messages: fake},
		"defaults:\n  read: allow\n  send: allow\n", auth.ScopeRead)

	zero := 0
	result := callTool(t, session, "wait_for_events", map[string]any{"timeout_seconds": zero})
	if result.IsError {
		t.Fatalf("wait_for_events failed: %s", resultText(result))
	}
	output := decodeStructured[waitForEventsOutput](t, result)
	if !output.TimedOut || output.NextCursor == "" {
		t.Fatalf("timeout output = %+v", output)
	}

	// Add an event and resume from the cursor returned by the timed-out call.
	fake.mu.Lock()
	fake.latest = 3
	fake.events = append(fake.events, store.EventRecord{
		Seq:       3,
		AccountID: "wa:demo",
		Type:      "message.new",
		CreatedAt: time.Now(),
		Payload:   eventPayload(t),
	})
	fake.mu.Unlock()

	resumed := callTool(t, session, "wait_for_events", map[string]any{"cursor": output.NextCursor, "timeout_seconds": zero})
	if resumed.IsError {
		t.Fatalf("resumed wait_for_events failed: %s", resultText(resumed))
	}
	resumedOutput := decodeStructured[waitForEventsOutput](t, resumed)
	if resumedOutput.TimedOut || len(resumedOutput.Events) != 1 || resumedOutput.Events[0].Seq != 3 {
		t.Fatalf("resumed output = %+v", resumedOutput)
	}
	if resumedOutput.Events[0].Message == nil || resumedOutput.Events[0].Message.Text != "new message" {
		t.Fatalf("event message = %+v", resumedOutput.Events[0].Message)
	}
}

func eventPayload(t *testing.T) []byte {
	t.Helper()
	event := &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_MESSAGE_NEW,
		Payload: &connectorv1.Event_MessageNew{MessageNew: &connectorv1.Message{
			Id:        "wa:demo:alice#m3",
			ChatId:    "wa:demo:alice@s.whatsapp.net",
			Timestamp: timestamppb.New(time.Now()),
			Kind:      connectorv1.MessageKind_MESSAGE_KIND_TEXT,
			Text:      "new message",
		}},
	}
	encoded, err := protojsonMarshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	return encoded
}

func protojsonMarshal(event *connectorv1.Event) ([]byte, error) {
	return protojson.MarshalOptions{UseProtoNames: true}.Marshal(event)
}
