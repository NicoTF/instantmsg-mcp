package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
	"github.com/NicoTF/instantmsg-mcp/internal/connector/whatsapp/store"
)

// lidResolver maps Linked IDs to phone-number JIDs and back.
// *sqlstore.CachedLIDMap implements it.
type lidResolver interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
	GetLIDForPN(ctx context.Context, pn types.JID) (types.JID, error)
}

// contactLookup reads the whatsmeow contact store. It may be nil in tests.
type contactLookup interface {
	GetContact(ctx context.Context, user types.JID) (types.ContactInfo, error)
}

// webParser converts a history-sync WebMessageInfo into the same event shape as
// a live message. whatsmeow.Client.ParseWebMessage implements it.
type webParser func(chatJID types.JID, message *waWeb.WebMessageInfo) (*events.Message, error)

// normalizer converts WhatsApp events into the normalized connector events
// stored in the outbox and the connector-local message mirror.
type normalizer struct {
	accountID string
	store     *store.Store
	lids      lidResolver
	contacts  contactLookup
	parseWeb  webParser
	logger    *slog.Logger
}

func newNormalizer(accountID string, st *store.Store, logger *slog.Logger) *normalizer {
	if logger == nil {
		logger = slog.Default()
	}
	return &normalizer{accountID: accountID, store: st, logger: logger}
}

func (n *normalizer) setLIDResolver(resolver lidResolver) { n.lids = resolver }
func (n *normalizer) setContacts(lookup contactLookup)    { n.contacts = lookup }
func (n *normalizer) setWebParser(parser webParser)       { n.parseWeb = parser }

// handleMessage normalizes a live message.
func (n *normalizer) handleMessage(ctx context.Context, evt *events.Message) error {
	return n.ingestEvent(ctx, evt, false)
}

// ingestEvent mirrors and emits one message event. history imports do not
// increase the unread counter: the phone reports it on the conversation.
func (n *normalizer) ingestEvent(ctx context.Context, evt *events.Message, history bool) error {
	if evt == nil || evt.Info.Chat.IsEmpty() || evt.Info.ID == "" {
		return nil
	}
	if evt.Info.Chat.Server == types.BroadcastServer {
		return nil
	}
	content, ok := parseContent(evt)
	if !ok {
		return nil
	}
	kind := ChatKindFor(evt.Info.Chat)
	chatAlt := evt.Info.SenderAlt
	if evt.Info.IsFromMe {
		chatAlt = evt.Info.RecipientAlt
	}
	nativeJID, aliases, err := n.resolveChat(ctx, evt.Info.Chat, chatAlt)
	if err != nil {
		return err
	}
	chatID := store.ChatID(n.accountID, nativeJID)

	timestamp := evt.Info.Timestamp.UTC()
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	}
	delta := int32(0)
	if !history && !evt.Info.IsFromMe && countsAsUnread(content.Kind) {
		delta = 1
	}
	seed := store.ChatSeed{
		NativeJID:     nativeJID,
		Kind:          kind,
		Aliases:       aliases,
		LastMessageAt: timestamp,
		UnreadDelta:   delta,
	}
	if kind == connectorv1.ChatKind_CHAT_KIND_DIRECT && !history {
		// The push name belongs to the sender: on outgoing messages it is the
		// account's own name. History imports title the chat from the
		// conversation seed before replaying messages.
		pushName := ""
		if !evt.Info.IsFromMe {
			pushName = evt.Info.PushName
		}
		jids := []types.JID{evt.Info.Chat, chatAlt}
		if !evt.Info.IsFromMe {
			jids = append(jids, evt.Info.Sender, evt.Info.SenderAlt)
		}
		seed.Title = n.directChatTitle(ctx, jids, pushName)
	}

	senderID := ""
	if sender := n.canonicalSender(ctx, evt.Info.Sender, evt.Info.SenderAlt); !sender.IsEmpty() {
		senderID = ContactID(n.accountID, sender)
	}
	replyToID := ""
	if content.ReactionTarget != "" {
		replyToID = store.MessageID(chatID, content.ReactionTarget)
	} else if content.ReplyToNative != "" {
		replyToID = store.MessageID(chatID, content.ReplyToNative)
	}

	if content.RevokeTarget != "" {
		return n.store.IngestDeletion(ctx, seed, content.RevokeTarget)
	}

	record := store.MessageRecord{
		Chat:      seed,
		NativeID:  evt.Info.ID,
		SenderID:  senderID,
		Timestamp: timestamp,
		Direction: directionFor(evt.Info.IsFromMe),
		Kind:      content.Kind,
		Text:      content.Text,
		ReplyToID: replyToID,
		MediaRef:  n.mediaRef(chatID, evt.Info.ID, content.Media),
		Payload:   marshalPayload(evt.Message),
		Raw:       rawMessageMetaJSON(evt, content),
	}
	if content.IsEdit {
		record.EditedAt = timestamp
		return n.store.IngestEdit(ctx, record)
	}
	inserted, err := n.store.IngestMessage(ctx, record)
	if err != nil {
		return err
	}
	n.logger.Debug("whatsapp message ingested",
		"chat_id", chatID,
		"message_id", evt.Info.ID,
		"type", content.Kind.String(),
		"inserted", inserted,
		"history", history,
	)
	if inserted && !history && evt.Info.IsFromMe && countsAsUnread(content.Kind) {
		// Writing in a chat from another device implies having read it.
		if _, _, err := n.store.ApplyRead(ctx, chatID, nil, timestamp); err != nil {
			return err
		}
	}
	return nil
}

// countsAsUnread reports whether WhatsApp counts a message kind as unread.
// Reactions and system notices do not raise the unread badge.
func countsAsUnread(kind connectorv1.MessageKind) bool {
	return kind != connectorv1.MessageKind_MESSAGE_KIND_REACTION &&
		kind != connectorv1.MessageKind_MESSAGE_KIND_SYSTEM
}

// handleReceipt normalizes a delivery/read receipt. Read receipts sent by the
// account's own devices also lower the mirrored unread counter.
func (n *normalizer) handleReceipt(ctx context.Context, evt *events.Receipt) error {
	if evt == nil || evt.Chat.IsEmpty() || len(evt.MessageIDs) == 0 {
		return nil
	}
	var receiptType connectorv1.ReceiptType
	switch evt.Type {
	case types.ReceiptTypeRead, types.ReceiptTypeReadSelf, types.ReceiptTypePlayed, types.ReceiptTypePlayedSelf:
		receiptType = connectorv1.ReceiptType_RECEIPT_TYPE_READ
	case types.ReceiptTypeDelivered:
		receiptType = connectorv1.ReceiptType_RECEIPT_TYPE_DELIVERED
	default:
		return nil
	}
	// Self receipt types identify a linked device even when the envelope
	// lacks the sender flag (for example a grouped receipt).
	own := evt.IsFromMe || evt.Type == types.ReceiptTypeReadSelf || evt.Type == types.ReceiptTypePlayedSelf
	alt := types.EmptyJID
	if own {
		alt = evt.RecipientAlt
	}
	nativeJID, _, err := n.resolveChat(ctx, evt.Chat, alt)
	if err != nil {
		return err
	}
	chatID := store.ChatID(n.accountID, nativeJID)
	ids := make([]string, 0, len(evt.MessageIDs))
	nativeIDs := make([]string, 0, len(evt.MessageIDs))
	for _, id := range evt.MessageIDs {
		if id != "" {
			ids = append(ids, store.MessageID(chatID, id))
			nativeIDs = append(nativeIDs, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	timestamp := evt.Timestamp.UTC()
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	}
	if err := n.store.IngestReceipt(ctx, &connectorv1.Receipt{
		ChatId:     chatID,
		MessageIds: ids,
		Type:       receiptType,
		Timestamp:  timestamppb.New(timestamp),
	}); err != nil {
		return err
	}
	if !own || receiptType != connectorv1.ReceiptType_RECEIPT_TYPE_READ {
		return nil
	}
	chat, changed, err := n.store.ApplyRead(ctx, chatID, nativeIDs, timestamp)
	if err != nil {
		return err
	}
	if changed {
		n.logger.Debug("whatsapp chat read on another device",
			"chat_id", chatID, "unread", chat.GetUnread())
	}
	return nil
}

// handleMarkChatAsRead mirrors "mark as read/unread" from another device.
func (n *normalizer) handleMarkChatAsRead(ctx context.Context, evt *events.MarkChatAsRead) error {
	if evt == nil || evt.JID.IsEmpty() || evt.Action == nil {
		return nil
	}
	nativeJID, _, err := n.resolveChat(ctx, evt.JID, types.EmptyJID)
	if err != nil {
		return err
	}
	chatID := store.ChatID(n.accountID, nativeJID)
	if !evt.Action.GetRead() {
		_, _, err := n.store.MarkChatUnread(ctx, chatID)
		return err
	}
	threshold := evt.Timestamp.UTC()
	if last := evt.Action.GetMessageRange().GetLastMessageTimestamp(); last > 0 {
		threshold = historyTimestamp(uint64(last))
	}
	_, _, err = n.store.ApplyRead(ctx, chatID, nil, threshold)
	return err
}

// handleArchive mirrors a chat (un)archived from another device.
func (n *normalizer) handleArchive(ctx context.Context, evt *events.Archive) error {
	if evt == nil || evt.JID.IsEmpty() || evt.Action == nil {
		return nil
	}
	archived := evt.Action.GetArchived()
	return n.updateChatFlags(ctx, evt.JID, store.ChatSeed{Archived: &archived})
}

// handleMute mirrors a chat (un)muted from another device.
func (n *normalizer) handleMute(ctx context.Context, evt *events.Mute) error {
	if evt == nil || evt.JID.IsEmpty() || evt.Action == nil {
		return nil
	}
	muted := isMuted(evt.Action.GetMuted(), evt.Action.GetMuteEndTimestamp(), time.Now())
	return n.updateChatFlags(ctx, evt.JID, store.ChatSeed{Muted: &muted})
}

// isMuted reports whether a mute action is in effect at now. A non-positive
// end timestamp (milliseconds) means muted until further notice.
func isMuted(muted bool, endMillis int64, now time.Time) bool {
	if !muted {
		return false
	}
	return endMillis <= 0 || time.UnixMilli(endMillis).After(now)
}

func (n *normalizer) updateChatFlags(ctx context.Context, jid types.JID, seed store.ChatSeed) error {
	if jid.Server == types.BroadcastServer {
		return nil
	}
	candidates, preferred := n.chatCandidates(ctx, jid, types.EmptyJID)
	nativeJID, aliases, err := n.storeChatResolution(ctx, candidates, preferred)
	if err != nil {
		return err
	}
	seed.NativeJID = nativeJID
	seed.Aliases = aliases
	seed.Kind = ChatKindFor(preferred)
	_, err = n.store.EnsureChat(ctx, seed)
	return err
}

// handleGroupInfo updates the mirrored chat title when group metadata changes.
func (n *normalizer) handleGroupInfo(ctx context.Context, info *events.GroupInfo) error {
	if info == nil || info.JID.Server != types.GroupServer {
		return nil
	}
	seed := store.ChatSeed{
		NativeJID: info.JID.String(),
		Kind:      connectorv1.ChatKind_CHAT_KIND_GROUP,
	}
	if info.Name != nil {
		seed.Title = info.Name.Name
	}
	_, err := n.store.EnsureChat(ctx, seed)
	return err
}

// handleJoinedGroup upserts a group the account was added to.
func (n *normalizer) handleJoinedGroup(ctx context.Context, info *types.GroupInfo) error {
	if info == nil || info.JID.Server != types.GroupServer {
		return nil
	}
	_, err := n.store.EnsureChat(ctx, store.ChatSeed{
		NativeJID: info.JID.String(),
		Kind:      connectorv1.ChatKind_CHAT_KIND_GROUP,
		Title:     info.Name,
	})
	return err
}

// handleHistorySync imports one history-sync blob. Replays are idempotent
// because messages are deduplicated by native id.
func (n *normalizer) handleHistorySync(ctx context.Context, data *waHistorySync.HistorySync) error {
	if data == nil || n.parseWeb == nil {
		return nil
	}
	imported := 0
	snapshot := carriesUnreadSnapshot(data.GetSyncType())
	for _, conversation := range data.GetConversations() {
		chatJID, err := types.ParseJID(conversation.GetID())
		if err != nil || chatJID.IsEmpty() || chatJID.Server == types.BroadcastServer {
			continue
		}
		aliases := conversationAliases(conversation, chatJID)
		preferred := preferredConversationJID(chatJID, aliases)
		nativeJID, allAliases, err := n.resolveChatCandidates(ctx, chatJID, aliases, preferred)
		if err != nil {
			n.logger.Warn("whatsapp history chat resolve failed", "error", err)
			continue
		}
		kind := ChatKindFor(preferred)
		seed := store.ChatSeed{
			NativeJID: nativeJID,
			Kind:      kind,
			Title:     conversation.GetName(),
			Aliases:   allAliases,
		}
		if kind == connectorv1.ChatKind_CHAT_KIND_DIRECT {
			identities := parseUserJIDs(append([]string{chatJID.String(), preferred.String()}, allAliases...)...)
			seed.Title = n.directChatTitle(ctx, identities,
				firstNonEmpty(conversation.GetDisplayName(), conversation.GetName()))
		}
		if conversation.UnreadCount != nil || conversation.GetMarkedAsUnread() {
			unread := int32(conversation.GetUnreadCount()) //nolint:gosec // WhatsApp unread counts are bounded
			if conversation.GetMarkedAsUnread() && unread == 0 {
				unread = 1
			}
			seed.UnreadSet = &unread
			seed.UnreadSnapshot = snapshot
		}
		if conversation.Archived != nil {
			archived := conversation.GetArchived()
			seed.Archived = &archived
		}
		seed.LastMessageAt = historyTimestamp(conversation.GetConversationTimestamp())
		if seed.LastMessageAt.IsZero() {
			seed.LastMessageAt = historyTimestamp(conversation.GetLastMsgTimestamp())
		}
		if _, err := n.store.EnsureChat(ctx, seed); err != nil {
			n.logger.Warn("whatsapp history chat upsert failed", "error", err)
			continue
		}
		for _, historyMessage := range conversation.GetMessages() {
			raw := historyMessage.GetMessage()
			if raw == nil {
				continue
			}
			evt, err := n.parseWeb(preferred, raw)
			if err != nil || evt == nil || evt.Info.ID == "" {
				continue
			}
			if err := n.ingestEvent(ctx, evt, true); err != nil {
				n.logger.Warn("whatsapp history message import failed", "error", err)
				continue
			}
			imported++
		}
	}
	n.logger.Info("whatsapp history sync imported",
		"sync_type", data.GetSyncType().String(),
		"conversations", len(data.GetConversations()),
		"messages", imported,
	)
	return nil
}

// handleContact re-titles the mirrored direct chat after a contact, push-name
// or business-name change from another device.
func (n *normalizer) handleContact(ctx context.Context, jid, alt types.JID) error {
	if jid.IsEmpty() || jid.Server == types.BroadcastServer || jid.Server == types.GroupServer ||
		jid.Server == types.NewsletterServer {
		return nil
	}
	candidates, preferred := n.chatCandidates(ctx, jid, alt)
	nativeJID, found, err := n.store.ResolveChatJID(ctx, candidates, preferred.String())
	if err != nil || !found {
		return err
	}
	chat, chatNativeJID, err := n.store.GetChat(ctx, store.ChatID(n.accountID, nativeJID))
	if err != nil {
		if errors.Is(err, store.ErrChatNotFound) {
			return nil
		}
		return err
	}
	identities := parseUserJIDs(append(candidates, chatNativeJID)...)
	title := n.directChatTitle(ctx, identities, "")
	if title == "" || chat.GetTitle() == title {
		return nil
	}
	_, err = n.store.EnsureChat(ctx, store.ChatSeed{
		NativeJID: nativeJID,
		Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
		Title:     title,
		Aliases:   candidates,
	})
	return err
}

// retitleDirectChats refreshes the title of every mirrored direct chat from the
// contact store. It is safe to run on every connector start: unchanged titles
// do not emit events.
func (n *normalizer) retitleDirectChats(ctx context.Context) (int, error) {
	chats, err := n.store.ListDirectChats(ctx)
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, chat := range chats {
		if ctx.Err() != nil {
			return updated, ctx.Err()
		}
		identities := parseUserJIDs(append([]string{chat.NativeJID}, chat.Aliases...)...)
		title := n.directChatTitle(ctx, identities, "")
		if title == "" || title == chat.Title {
			continue
		}
		if _, err := n.store.EnsureChat(ctx, store.ChatSeed{
			NativeJID: chat.NativeJID,
			Kind:      connectorv1.ChatKind_CHAT_KIND_DIRECT,
			Title:     title,
			Aliases:   chat.Aliases,
		}); err != nil {
			n.logger.Warn("whatsapp chat title backfill failed", "chat", chat.NativeJID, "error", err)
			continue
		}
		updated++
	}
	return updated, nil
}

// carriesUnreadSnapshot reports whether a history sync type reports the
// phone's current unread counters, as sent right after pairing.
func carriesUnreadSnapshot(syncType waHistorySync.HistorySync_HistorySyncType) bool {
	switch syncType {
	case waHistorySync.HistorySync_INITIAL_BOOTSTRAP, waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_FULL:
		return true
	default:
		return false
	}
}

// appendAccountStatus emits an account.status event.
func (n *normalizer) appendAccountStatus(ctx context.Context, status connectorv1.AccountStatus, reason string) error {
	return n.store.Outbox().Append(ctx, &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_ACCOUNT_STATUS,
		Payload: &connectorv1.Event_AccountStatus{
			AccountStatus: &connectorv1.AccountStatusUpdate{Status: status, Reason: reason},
		},
	})
}

// resolveChat canonicalizes a chat JID and returns its native JID plus every
// alias that should map to the same mirror row. alt is the alternate address
// (phone number or LID) reported by whatsmeow when available.
func (n *normalizer) resolveChat(ctx context.Context, jid, alt types.JID) (string, []string, error) {
	candidates, preferred := n.chatCandidates(ctx, jid, alt)
	return n.storeChatResolution(ctx, candidates, preferred)
}

func (n *normalizer) resolveChatCandidates(ctx context.Context, jid types.JID, extraAliases []string, preferred types.JID) (string, []string, error) {
	candidates, preferred := n.chatCandidates(ctx, jid, preferred)
	return n.storeChatResolution(ctx, dedupeStrings(append(candidates, extraAliases...)), preferred)
}

func (n *normalizer) storeChatResolution(ctx context.Context, candidates []string, preferred types.JID) (string, []string, error) {
	aliases := dedupeStrings(candidates)
	existing, found, err := n.store.ResolveChatJID(ctx, aliases, preferred.String())
	if err != nil {
		return "", nil, err
	}
	if found {
		return existing, aliases, nil
	}
	return preferred.String(), aliases, nil
}

// chatCandidates lists the possible native JIDs of a chat: the JID itself and
// the phone number or LID when known.
func (n *normalizer) chatCandidates(ctx context.Context, jid, alt types.JID) ([]string, types.JID) {
	candidates := []string{jid.String()}
	preferred := jid
	switch {
	case IsLID(jid):
		var phone types.JID
		if !alt.IsEmpty() && !IsLID(alt) && IsUserJID(alt) {
			phone = alt
		} else {
			phone = n.phoneFor(ctx, jid)
		}
		if !phone.IsEmpty() {
			candidates = append(candidates, phone.String())
			preferred = phone
		}
	case IsLID(alt):
		if alt != jid {
			candidates = append(candidates, alt.String())
		}
	case IsUserJID(jid):
		if lid := n.lidFor(ctx, jid); !lid.IsEmpty() {
			candidates = append(candidates, lid.String())
		}
	}
	return candidates, preferred
}

// canonicalSender resolves a sender JID to the phone-number form when possible.
func (n *normalizer) canonicalSender(ctx context.Context, jid, alt types.JID) types.JID {
	if jid.IsEmpty() {
		return jid
	}
	if !IsLID(jid) {
		return jid
	}
	if !alt.IsEmpty() && !IsLID(alt) && IsUserJID(alt) {
		return alt
	}
	if phone := n.phoneFor(ctx, jid); !phone.IsEmpty() {
		return phone
	}
	return jid
}

func (n *normalizer) phoneFor(ctx context.Context, lid types.JID) types.JID {
	if n.lids == nil || !IsLID(lid) {
		return types.EmptyJID
	}
	phone, err := n.lids.GetPNForLID(ctx, lid)
	if err != nil || phone.IsEmpty() || IsLID(phone) {
		return types.EmptyJID
	}
	return phone
}

func (n *normalizer) lidFor(ctx context.Context, pn types.JID) types.JID {
	if n.lids == nil || pn.IsEmpty() || IsLID(pn) || !IsUserJID(pn) {
		return types.EmptyJID
	}
	lid, err := n.lids.GetLIDForPN(ctx, pn)
	if err != nil || lid.IsEmpty() || !IsLID(lid) {
		return types.EmptyJID
	}
	return lid
}

// contactDisplayName returns the display name of contact info with the same
// precedence as the Contact.display_name exposed by ListContacts.
func contactDisplayName(info types.ContactInfo) string {
	name, _ := contactNameRank(info)
	return name
}

// contactNameRank returns the contact name and a rank that prefers names from
// the address book over profile and business names.
func contactNameRank(info types.ContactInfo) (string, int) {
	switch {
	case strings.TrimSpace(info.FullName) != "":
		return strings.TrimSpace(info.FullName), 3
	case strings.TrimSpace(info.FirstName) != "":
		return strings.TrimSpace(info.FirstName), 3
	case strings.TrimSpace(info.PushName) != "":
		return strings.TrimSpace(info.PushName), 2
	case strings.TrimSpace(info.BusinessName) != "":
		return strings.TrimSpace(info.BusinessName), 1
	default:
		return "", 0
	}
}

// identityJIDs expands every user JID with its LID or phone-number alternate,
// so contact lookups work regardless of which identity WhatsApp reports.
func (n *normalizer) identityJIDs(ctx context.Context, jids ...types.JID) []types.JID {
	seen := make(map[string]struct{}, len(jids)*2)
	identities := make([]types.JID, 0, len(jids)*2)
	add := func(jid types.JID) {
		if jid.IsEmpty() || !IsUserJID(jid) {
			return
		}
		key := jid.String()
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		identities = append(identities, jid)
	}
	for _, jid := range jids {
		add(jid)
	}
	for index := 0; index < len(identities); index++ {
		jid := identities[index]
		if IsLID(jid) {
			add(n.phoneFor(ctx, jid))
			continue
		}
		add(n.lidFor(ctx, jid))
	}
	return identities
}

// resolvedContactName returns the best display name across every identity of a
// contact. Saved names win over push and business names; ties keep the earliest
// identity, which is the chat's preferred address.
func (n *normalizer) resolvedContactName(ctx context.Context, jids ...types.JID) string {
	if n.contacts == nil {
		return ""
	}
	bestName := ""
	bestRank := 0
	for _, jid := range n.identityJIDs(ctx, jids...) {
		info, err := n.contacts.GetContact(ctx, jid)
		if err != nil || !info.Found {
			continue
		}
		name, rank := contactNameRank(info)
		if rank > bestRank {
			bestName, bestRank = name, rank
		}
	}
	return bestName
}

// directChatTitle resolves a direct chat title from the contact store and
// falls back to the platform-provided name.
func (n *normalizer) directChatTitle(ctx context.Context, jids []types.JID, fallback string) string {
	if name := n.resolvedContactName(ctx, jids...); name != "" {
		return name
	}
	return strings.TrimSpace(fallback)
}

func parseUserJIDs(values ...string) []types.JID {
	jids := make([]types.JID, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		jid, err := types.ParseJID(raw)
		if err != nil || jid.IsEmpty() || !IsUserJID(jid) {
			continue
		}
		key := jid.String()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		jids = append(jids, jid)
	}
	return jids
}

// mediaRef builds the lazy media reference of a message. Bytes arrive in M4.
func (n *normalizer) mediaRef(chatID, nativeID string, meta *mediaMeta) *connectorv1.MediaRef {
	if meta == nil {
		return nil
	}
	messageID := store.MessageID(chatID, nativeID)
	return &connectorv1.MediaRef{
		MediaId:   messageID + "#media",
		ChatId:    chatID,
		MessageId: messageID,
		MimeType:  meta.MimeType,
		FileName:  meta.FileName,
		SizeBytes: meta.SizeBytes,
	}
}

type rawMessageMeta struct {
	Chat       string `json:"chat"`
	Message    string `json:"message"`
	Type       string `json:"type,omitempty"`
	FromMe     bool   `json:"from_me,omitempty"`
	Group      bool   `json:"group,omitempty"`
	HasMedia   bool   `json:"has_media,omitempty"`
	IsEdit     bool   `json:"is_edit,omitempty"`
	IsRevoke   bool   `json:"is_revoke,omitempty"`
	IsReaction bool   `json:"is_reaction,omitempty"`
	ViewOnce   bool   `json:"view_once,omitempty"`
	Ephemeral  bool   `json:"ephemeral,omitempty"`
}

func rawMessageMetaJSON(evt *events.Message, content parsedContent) []byte {
	encoded, err := json.Marshal(rawMessageMeta{
		Chat:       evt.Info.Chat.String(),
		Message:    evt.Info.ID,
		Type:       content.Kind.String(),
		FromMe:     evt.Info.IsFromMe,
		Group:      evt.Info.IsGroup,
		HasMedia:   content.Media != nil,
		IsEdit:     content.IsEdit,
		IsRevoke:   content.RevokeTarget != "",
		IsReaction: content.ReactionTarget != "",
		ViewOnce:   evt.IsViewOnce,
		Ephemeral:  evt.IsEphemeral,
	})
	if err != nil {
		return nil
	}
	return encoded
}

func marshalPayload(message *waE2E.Message) []byte {
	if message == nil {
		return nil
	}
	encoded, err := proto.Marshal(message)
	if err != nil {
		return nil
	}
	return encoded
}

func directionFor(fromMe bool) connectorv1.Direction {
	if fromMe {
		return connectorv1.Direction_DIRECTION_OUTGOING
	}
	return connectorv1.Direction_DIRECTION_INCOMING
}

func conversationAliases(conversation *waHistorySync.Conversation, chatJID types.JID) []string {
	aliases := make([]string, 0, 4)
	rawJIDs := []string{conversation.GetNewJID(), conversation.GetOldJID()}
	if IsUserJID(chatJID) {
		rawJIDs = append(rawJIDs, conversation.GetPnJID(), conversation.GetLidJID())
	}
	for _, raw := range rawJIDs {
		jid, err := types.ParseJID(raw)
		if err != nil || jid.IsEmpty() || jid == chatJID {
			continue
		}
		aliases = append(aliases, jid.String())
	}
	return aliases
}

func preferredConversationJID(chatJID types.JID, aliases []string) types.JID {
	preferred := chatJID
	if IsLID(chatJID) {
		for _, raw := range aliases {
			candidate, err := types.ParseJID(raw)
			if err == nil && !IsLID(candidate) && IsUserJID(candidate) {
				preferred = candidate
				break
			}
		}
	}
	return preferred
}

// historyTimestamp normalizes history-sync timestamps, which are usually Unix
// seconds but occasionally reported in milliseconds.
func historyTimestamp(value uint64) time.Time {
	if value == 0 {
		return time.Time{}
	}
	if value > 1_000_000_000_000 {
		return time.UnixMilli(int64(value)).UTC() //nolint:gosec // bounded by chat history
	}
	return time.Unix(int64(value), 0).UTC() //nolint:gosec // bounded by chat history
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
