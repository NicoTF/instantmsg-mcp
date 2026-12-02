package gateway

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/encoding/protojson"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/store"
)

const (
	defaultEventWait = 25
	maxEventWait     = 25
)

// waitForEventsInput is the long-poll request.
type waitForEventsInput struct {
	Cursor         string   `json:"cursor,omitempty" jsonschema:"opaque cursor returned in next_cursor; omit to wait for new events"`
	AccountID      string   `json:"account_id,omitempty" jsonschema:"optional opaque account id filter"`
	Types          []string `json:"types,omitempty" jsonschema:"optional event types: message.new, message.edited, message.deleted, receipt, chat.updated, account.status"`
	Limit          int      `json:"limit,omitempty" jsonschema:"page size between 1 and 100; defaults to 50"`
	TimeoutSeconds *int     `json:"timeout_seconds,omitempty" jsonschema:"long-poll timeout between 0 and 25 seconds; defaults to 25"`
}

type receiptView struct {
	ChatID        string     `json:"chat_id"`
	MessageIDs    []string   `json:"message_ids,omitempty"`
	Type          string     `json:"type"`
	Timestamp     *time.Time `json:"timestamp,omitempty"`
	UpToMessageID string     `json:"up_to_message_id,omitempty"`
}

type accountStatusView struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type eventView struct {
	Seq           uint64             `json:"seq"`
	Type          EventType          `json:"type"`
	AccountID     string             `json:"account_id"`
	CreatedAt     time.Time          `json:"created_at"`
	ChatID        string             `json:"chat_id,omitempty"`
	MessageID     string             `json:"message_id,omitempty"`
	Message       *messageView       `json:"message,omitempty"`
	Chat          *chatView          `json:"chat,omitempty"`
	Receipt       *receiptView       `json:"receipt,omitempty"`
	AccountStatus *accountStatusView `json:"account_status,omitempty"`
}

type waitForEventsOutput struct {
	Events     []eventView `json:"events,omitempty"`
	NextCursor string      `json:"next_cursor,omitempty"`
	TimedOut   bool        `json:"timed_out,omitempty"`
	Error      *ToolError  `json:"error,omitempty"`
}

func (t *tools) waitForEvents(ctx context.Context, req *mcp.CallToolRequest, in waitForEventsInput) (*mcp.CallToolResult, waitForEventsOutput, error) {
	if err := t.requireRead(ctx, req); err != nil {
		return nil, waitForEventsOutput{}, err
	}
	if t.messages == nil {
		return nil, waitForEventsOutput{}, newToolError(codeUnavailable, "events are unavailable because the gateway store is not configured")
	}
	limit, err := normalizeLimit(in.Limit)
	if err != nil {
		return nil, waitForEventsOutput{}, err
	}
	timeoutSeconds := defaultEventWait
	if in.TimeoutSeconds != nil {
		timeoutSeconds = *in.TimeoutSeconds
	}
	if timeoutSeconds < 0 || timeoutSeconds > maxEventWait {
		return nil, waitForEventsOutput{}, invalidArgument(fmt.Sprintf("timeout_seconds must be between 0 and %d", maxEventWait))
	}
	types, toolErr := normalizeEventTypes(in.Types)
	if toolErr != nil {
		return nil, waitForEventsOutput{}, toolErr
	}

	accountID := in.AccountID
	afterSeq := uint64(0)
	cursorProvided := in.Cursor != ""
	if cursorProvided {
		decoded, err := decodeEventCursor(in.Cursor)
		if err != nil {
			return nil, waitForEventsOutput{}, invalidArgument("cursor is invalid")
		}
		accountID, types, afterSeq = decoded.AccountID, decoded.Types, decoded.AfterSeq
	} else {
		head, err := t.messages.LatestEventSeq(ctx, accountID)
		if err != nil {
			return nil, waitForEventsOutput{}, newToolError(codeUnavailable, "could not read the event cursor")
		}
		afterSeq = head
	}
	if accountID != "" {
		if _, ok := t.connectors.Lookup(accountID); !ok {
			return nil, waitForEventsOutput{}, newToolError(codeNotFound, "account is not configured")
		}
	}

	deadline := time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
	for {
		callCtx, cancel := context.WithTimeout(ctx, searchTimeout)
		records, err := t.messages.ListEvents(callCtx, store.EventQuery{
			AfterSeq:  afterSeq,
			AccountID: accountID,
			Types:     types,
			Limit:     limit,
		})
		cancel()
		if err != nil {
			return nil, waitForEventsOutput{}, newToolError(codeUnavailable, "could not read events")
		}
		if len(records) > 0 {
			more := len(records) > limit
			if more {
				records = records[:limit]
			}
			views := make([]eventView, 0, len(records))
			for _, record := range records {
				if view, ok := eventViewFromRecord(record); ok {
					views = append(views, view)
				}
			}
			if len(views) == 0 {
				// Only malformed rows were returned; advance past them.
				afterSeq = records[len(records)-1].Seq
				continue
			}
			next := records[len(records)-1].Seq
			output := waitForEventsOutput{Events: views}
			output.NextCursor, toolErr = t.encodeEventCursor(next, accountID, types)
			if toolErr != nil {
				return nil, waitForEventsOutput{}, toolErr
			}
			summary := fmt.Sprintf("%d event(s)", len(views))
			if more {
				summary += " (more available)"
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}}, output, nil
		}

		remaining := time.Until(deadline)
		if timeoutSeconds == 0 || remaining <= 0 {
			next, err := t.messages.LatestEventSeq(ctx, accountID)
			if err != nil || next < afterSeq {
				next = afterSeq
			}
			output := waitForEventsOutput{TimedOut: true}
			output.NextCursor, toolErr = t.encodeEventCursor(next, accountID, types)
			if toolErr != nil {
				return nil, waitForEventsOutput{}, toolErr
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "no new events"}}}, output, nil
		}
		if ctx.Err() != nil {
			return nil, waitForEventsOutput{}, newToolError(codeCanceled, "request canceled")
		}
		wait := remaining
		if wait > time.Second {
			wait = time.Second
		}
		t.notifier.Wait(ctx, wait)
	}
}

func (t *tools) encodeEventCursor(afterSeq uint64, accountID string, types []string) (string, *ToolError) {
	cursor, err := encodeCursor(eventCursor{
		Version:   cursorVersion,
		Tool:      "wait_for_events",
		AfterSeq:  afterSeq,
		AccountID: accountID,
		Types:     types,
	})
	if err != nil {
		return "", newToolError(codeInternal, "could not encode event cursor")
	}
	return cursor, nil
}

func eventViewFromRecord(record store.EventRecord) (eventView, bool) {
	view := eventView{
		Seq:       record.Seq,
		Type:      EventType(record.Type),
		AccountID: record.AccountID,
		CreatedAt: record.CreatedAt,
	}
	if len(record.Payload) == 0 {
		return view, true
	}
	event := &connectorv1.Event{}
	if err := protojson.Unmarshal(record.Payload, event); err != nil {
		return eventView{}, false
	}
	switch payload := event.GetPayload().(type) {
	case *connectorv1.Event_MessageNew:
		message := payload.MessageNew
		view.Message = messageViewPtr(message)
		view.ChatID = message.GetChatId()
		view.MessageID = message.GetId()
	case *connectorv1.Event_MessageEdited:
		message := payload.MessageEdited
		view.Message = messageViewPtr(message)
		view.ChatID = message.GetChatId()
		view.MessageID = message.GetId()
	case *connectorv1.Event_MessageDeleted:
		deleted := payload.MessageDeleted
		view.ChatID = deleted.GetChatId()
		view.MessageID = deleted.GetMessageId()
	case *connectorv1.Event_ChatUpdated:
		chat := payload.ChatUpdated.GetChat()
		if chat != nil {
			converted := chatViewFromProto(chat)
			view.Chat = &converted
			view.ChatID = chat.GetId()
		}
	case *connectorv1.Event_Receipt:
		receipt := payload.Receipt
		view.ChatID = receipt.GetChatId()
		view.Receipt = &receiptView{
			ChatID:        receipt.GetChatId(),
			MessageIDs:    receipt.GetMessageIds(),
			Type:          receiptTypeName(receipt.GetType()),
			Timestamp:     optionalTime(receipt.GetTimestamp()),
			UpToMessageID: receipt.GetUpToMessageId(),
		}
	case *connectorv1.Event_AccountStatus:
		status := payload.AccountStatus
		converted := accountStatusNameFromProto(status.GetStatus())
		view.AccountStatus = &accountStatusView{Status: converted, Reason: status.GetReason()}
	}
	return view, true
}

func messageViewPtr(message *connectorv1.Message) *messageView {
	if message == nil {
		return nil
	}
	converted := messageViewFromProto(message)
	return &converted
}

func receiptTypeName(value connectorv1.ReceiptType) string {
	switch value {
	case connectorv1.ReceiptType_RECEIPT_TYPE_DELIVERED:
		return "delivered"
	case connectorv1.ReceiptType_RECEIPT_TYPE_READ:
		return "read"
	default:
		return "unknown"
	}
}

func accountStatusNameFromProto(value connectorv1.AccountStatus) string {
	switch value {
	case connectorv1.AccountStatus_ACCOUNT_STATUS_CONNECTED:
		return "connected"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_PAIRING:
		return "pairing"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_LOGGED_OUT:
		return "logged_out"
	case connectorv1.AccountStatus_ACCOUNT_STATUS_BANNED:
		return "banned"
	default:
		return "offline"
	}
}

func normalizeEventTypes(values []string) ([]string, *ToolError) {
	if len(values) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(values))
	types := make([]string, 0, len(values))
	for _, value := range values {
		eventType := strings.ToLower(strings.TrimSpace(value))
		switch eventType {
		case "message.new", "message.edited", "message.deleted", "receipt", "chat.updated", "account.status":
		default:
			return nil, invalidArgument("types must contain only message.new, message.edited, message.deleted, receipt, chat.updated or account.status")
		}
		if _, exists := seen[eventType]; exists {
			continue
		}
		seen[eventType] = struct{}{}
		types = append(types, eventType)
	}
	return types, nil
}
