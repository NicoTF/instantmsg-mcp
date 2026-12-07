package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

// querier is the common surface of *pgxpool.Pool and pgx.Tx.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ChatSeed describes the chat metadata observed alongside a message or event.
type ChatSeed struct {
	NativeJID string
	Kind      connectorv1.ChatKind
	Title     string
	Archived  *bool
	Muted     *bool
	// UnreadSet is applied when the chat row is created. History sync uses it
	// because the phone reports the unread counter. Existing rows keep their
	// counter unless UnreadSnapshot is set.
	UnreadSet *int32
	// UnreadSnapshot marks UnreadSet as an authoritative phone snapshot: it
	// also overwrites the counter of an existing row, provided the row has not
	// seen messages newer than LastMessageAt since the snapshot was taken.
	UnreadSnapshot bool
	// UnreadDelta adjusts the unread counter for live incoming messages.
	UnreadDelta int32
	// LastMessageAt advances last_message_at when later than the stored value.
	LastMessageAt time.Time
	// Aliases are alternative JIDs of the same conversation (LID vs number).
	Aliases []string
}

// ListChatsOptions filters and paginates the chat mirror.
type ListChatsOptions struct {
	Query      string
	Kind       connectorv1.ChatKind
	UnreadOnly bool
	Limit      int
	Cursor     string
}

// DirectChat is a mirrored direct chat with every JID alias that resolves to
// it. Used to refresh titles from the contact store.
type DirectChat struct {
	NativeJID string
	Title     string
	Aliases   []string
}

type chatRow struct {
	accountID     string
	nativeJID     string
	chatID        string
	kind          string
	title         string
	unread        int32
	lastMessageAt *time.Time
	muted         bool
	archived      bool
}

func (r chatRow) proto() *connectorv1.Chat {
	chat := &connectorv1.Chat{
		Id:        r.chatID,
		AccountId: r.accountID,
		Kind:      chatKindFromName(r.kind),
		Title:     r.title,
		Unread:    r.unread,
		Muted:     r.muted,
		Archived:  r.archived,
	}
	if r.lastMessageAt != nil {
		chat.LastMessageAt = timestamppb.New(*r.lastMessageAt)
	}
	return chat
}

const chatColumns = `chat_id, native_jid, kind, title, unread, last_message_at, muted, archived`

// qualifiedChatColumns lists chatColumns for statements aliasing the chat
// table as c.
const qualifiedChatColumns = `c.chat_id, c.native_jid, c.kind, c.title, c.unread, c.last_message_at, c.muted, c.archived`

func scanChatRow(row pgx.Row) (chatRow, error) {
	var out chatRow
	err := row.Scan(&out.chatID, &out.nativeJID, &out.kind, &out.title, &out.unread,
		&out.lastMessageAt, &out.muted, &out.archived)
	return out, err
}

// ResolveChatJID returns the native JID of an already known chat when any of
// the candidate JIDs (LID or phone number) is known. preferred is checked
// first. It returns an empty string when the chat is unknown.
func (s *Store) ResolveChatJID(ctx context.Context, candidates []string, preferred string) (string, bool, error) {
	return resolveChatJID(ctx, s.pool, s.accountID, candidates, preferred)
}

func resolveChatJID(ctx context.Context, q querier, accountID string, candidates []string, preferred string) (string, bool, error) {
	if len(candidates) == 0 {
		return "", false, nil
	}
	var nativeJID string
	err := q.QueryRow(ctx, `
		SELECT c.native_jid
		FROM whatsapp_chats c
		WHERE c.account_id = $1
		  AND (c.native_jid = ANY($2) OR EXISTS (
			SELECT 1 FROM whatsapp_chat_aliases a
			WHERE a.account_id = c.account_id AND a.chat_id = c.chat_id
			  AND a.alias_jid = ANY($2)
		  ))
		ORDER BY CASE WHEN c.native_jid = $3 THEN 0 ELSE 1 END, c.native_jid
		LIMIT 1`, accountID, candidates, preferred).Scan(&nativeJID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("resolve chat: %w", err)
	}
	return nativeJID, true, nil
}

// EnsureChat upserts a chat and emits chat.updated when its metadata changed.
func (s *Store) EnsureChat(ctx context.Context, seed ChatSeed) (*connectorv1.Chat, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("ensure chat: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	chat, changed, err := s.upsertChatTx(ctx, tx, seed)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("ensure chat: commit: %w", err)
	}
	return chat, nil
}

// upsertChatTx writes the chat row inside tx and reports whether a chat.updated
// event should be emitted.
func (s *Store) upsertChatTx(ctx context.Context, tx pgx.Tx, seed ChatSeed) (*connectorv1.Chat, bool, error) {
	if seed.NativeJID == "" {
		return nil, false, errors.New("upsert chat: native jid is required")
	}
	candidates := make([]string, 0, len(seed.Aliases)+1)
	candidates = append(candidates, seed.NativeJID)
	candidates = append(candidates, seed.Aliases...)
	nativeJID, _, err := resolveChatJID(ctx, tx, s.accountID, candidates, seed.NativeJID)
	if err != nil {
		return nil, false, err
	}
	if nativeJID == "" {
		nativeJID = seed.NativeJID
	}
	chatID := ChatID(s.accountID, nativeJID)

	previous, err := scanChatRow(tx.QueryRow(ctx, `
		SELECT `+chatColumns+` FROM whatsapp_chats
		WHERE account_id = $1 AND chat_id = $2 FOR UPDATE`, s.accountID, chatID))
	created := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !created {
		return nil, false, fmt.Errorf("upsert chat: read existing: %w", err)
	}

	kind := seed.Kind
	if kind == connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED {
		kind = connectorv1.ChatKind_CHAT_KIND_DIRECT
		if !created {
			kind = chatKindFromName(previous.kind)
		}
	}
	title := seed.Title
	if title == "" && !created {
		title = previous.title
	}
	var unread int32
	if created {
		switch {
		case seed.UnreadSet != nil && *seed.UnreadSet > 0:
			unread = *seed.UnreadSet
		case seed.UnreadDelta > 0:
			unread = seed.UnreadDelta
		}
	} else {
		unread = previous.unread + seed.UnreadDelta
		if seed.UnreadSnapshot && seed.UnreadSet != nil && !seed.LastMessageAt.IsZero() &&
			(previous.lastMessageAt == nil || !previous.lastMessageAt.After(seed.LastMessageAt)) {
			unread = *seed.UnreadSet
		}
		if unread < 0 {
			unread = 0
		}
	}
	unreadSynced := !created && seed.UnreadSnapshot && unread != previous.unread
	var lastMessageAt *time.Time
	if !created {
		lastMessageAt = previous.lastMessageAt
	}
	if !seed.LastMessageAt.IsZero() && (lastMessageAt == nil || seed.LastMessageAt.After(*lastMessageAt)) {
		value := seed.LastMessageAt.UTC()
		lastMessageAt = &value
	}
	muted, archived := false, false
	if !created {
		muted, archived = previous.muted, previous.archived
	}
	if seed.Muted != nil {
		muted = *seed.Muted
	}
	if seed.Archived != nil {
		archived = *seed.Archived
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO whatsapp_chats
			(account_id, chat_id, native_jid, kind, title, unread, last_message_at, muted, archived)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (account_id, chat_id) DO UPDATE
		SET kind = EXCLUDED.kind,
		    title = EXCLUDED.title,
		    unread = EXCLUDED.unread,
		    last_message_at = EXCLUDED.last_message_at,
		    muted = EXCLUDED.muted,
		    archived = EXCLUDED.archived,
		    updated_at = now()`,
		s.accountID, chatID, nativeJID, chatKindName(kind), title, unread,
		lastMessageAt, muted, archived); err != nil {
		return nil, false, fmt.Errorf("upsert chat: %w", err)
	}

	aliasSet := make(map[string]struct{}, len(candidates))
	for _, alias := range candidates {
		if alias == "" {
			continue
		}
		if _, exists := aliasSet[alias]; exists {
			continue
		}
		aliasSet[alias] = struct{}{}
		if _, err := tx.Exec(ctx, `
			INSERT INTO whatsapp_chat_aliases (account_id, alias_jid, chat_id)
			VALUES ($1, $2, $3)
			ON CONFLICT (account_id, alias_jid) DO NOTHING`,
			s.accountID, alias, chatID); err != nil {
			return nil, false, fmt.Errorf("upsert chat alias: %w", err)
		}
	}

	row := chatRow{
		accountID:     s.accountID,
		nativeJID:     nativeJID,
		chatID:        chatID,
		kind:          chatKindName(kind),
		title:         title,
		unread:        unread,
		lastMessageAt: lastMessageAt,
		muted:         muted,
		archived:      archived,
	}
	changed := created || title != previous.title || row.kind != previous.kind ||
		muted != previous.muted || archived != previous.archived || unreadSynced
	return row.proto(), changed, nil
}

// countableIncoming is the SQL predicate, over whatsapp_messages aliased as m,
// matching the messages that WhatsApp counts as unread: incoming, not deleted,
// and neither reactions nor system notices.
const countableIncoming = `m.direction = 'incoming' AND NOT m.deleted AND m.kind NOT IN ('reaction', 'system')`

// ApplyRead lowers the unread counter of a chat after the account read it on
// another device. The read covers every message up to the newest of nativeIDs
// known to the mirror, or up to fallback when none is known. The counter
// becomes the number of countable incoming messages newer than that point and
// never increases. It emits chat.updated and reports true only when the
// counter changed; unknown chats are ignored.
func (s *Store) ApplyRead(ctx context.Context, chatID string, nativeIDs []string, fallback time.Time) (*connectorv1.Chat, bool, error) {
	if fallback.IsZero() {
		fallback = time.Now().UTC()
	}
	if nativeIDs == nil {
		nativeIDs = []string{}
	}
	return s.updateChatUnread(ctx, "apply read", `
		WITH threshold AS (
			SELECT COALESCE((
				SELECT max(ts) FROM whatsapp_messages
				WHERE account_id = $1 AND chat_id = $2 AND native_id = ANY($3)
			), $4::timestamptz) AS ts
		), remaining AS (
			SELECT count(*)::integer AS n
			FROM whatsapp_messages m, threshold t
			WHERE m.account_id = $1 AND m.chat_id = $2 AND m.ts > t.ts AND `+countableIncoming+`
		)
		UPDATE whatsapp_chats c
		SET unread = r.n, updated_at = now()
		FROM remaining r
		WHERE c.account_id = $1 AND c.chat_id = $2 AND c.unread > r.n
		RETURNING `+qualifiedChatColumns,
		s.accountID, chatID, nativeIDs, fallback.UTC())
}

// MarkChatUnread mirrors "mark as unread" from another device. WhatsApp keeps
// no count for it, so a read chat gets an unread counter of one.
func (s *Store) MarkChatUnread(ctx context.Context, chatID string) (*connectorv1.Chat, bool, error) {
	return s.updateChatUnread(ctx, "mark chat unread", `
		UPDATE whatsapp_chats c SET unread = 1, updated_at = now()
		WHERE c.account_id = $1 AND c.chat_id = $2 AND c.unread = 0
		RETURNING `+qualifiedChatColumns, s.accountID, chatID)
}

// updateChatUnread runs one UPDATE ... RETURNING statement on a chat row and
// emits chat.updated when a row changed.
func (s *Store) updateChatUnread(ctx context.Context, action, query string, args ...any) (*connectorv1.Chat, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("%s: begin: %w", action, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanChatRow(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", action, err)
	}
	row.accountID = s.accountID
	chat := row.proto()
	if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("%s: commit: %w", action, err)
	}
	return chat, true, nil
}

// ReconcileUnread lowers stale counters using replies and retained read events.
// A read for a known incoming direct message identifies our own read. Group
// receipts are ambiguous and a later chat update may be a manual unread mark.
// It emits chat.updated for every changed chat and returns how many changed.
func (s *Store) ReconcileUnread(ctx context.Context) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("reconcile unread: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		WITH last_update AS (
			SELECT payload #>> '{chat_updated,chat,id}' AS chat_id, max(seq) AS seq
			FROM events
			WHERE account_id = $1 AND type = 'chat.updated'
			GROUP BY 1
		), reads AS (
			SELECT m.chat_id, m.ts
			FROM events e
			JOIN whatsapp_chats c ON c.account_id = e.account_id
			  AND c.chat_id = e.payload #>> '{receipt,chat_id}'
			  AND c.kind = 'direct' AND c.unread > 0
			LEFT JOIN last_update u ON u.chat_id = c.chat_id
			CROSS JOIN LATERAL jsonb_array_elements_text(e.payload #> '{receipt,message_ids}') AS ids(id)
			JOIN whatsapp_messages m ON m.account_id = c.account_id
			  AND m.chat_id = c.chat_id AND m.message_id = ids.id
			WHERE e.account_id = $1 AND e.type = 'receipt'
			  AND e.payload #>> '{receipt,type}' = 'RECEIPT_TYPE_READ'
			  AND (u.seq IS NULL OR e.seq > u.seq)
			  AND `+countableIncoming+`
			UNION ALL
			SELECT chat_id, ts FROM whatsapp_messages
			WHERE account_id = $1 AND direction = 'outgoing'
		), last_read AS (
			SELECT chat_id, max(ts) AS ts FROM reads GROUP BY chat_id
		), remaining AS (
			SELECT c.chat_id, (
				SELECT count(*)::integer FROM whatsapp_messages m
				WHERE m.account_id = c.account_id AND m.chat_id = c.chat_id
				  AND m.ts > l.ts AND `+countableIncoming+`
			) AS n
			FROM whatsapp_chats c
			JOIN last_read l ON l.chat_id = c.chat_id
			WHERE c.account_id = $1 AND c.unread > 0
		)
		UPDATE whatsapp_chats c
		SET unread = r.n, updated_at = now()
		FROM remaining r
		WHERE c.account_id = $1 AND c.chat_id = r.chat_id AND c.unread > r.n
		RETURNING `+qualifiedChatColumns, s.accountID)
	if err != nil {
		return 0, fmt.Errorf("reconcile unread: %w", err)
	}
	var changed []*connectorv1.Chat
	for rows.Next() {
		row, err := scanChatRow(rows)
		if err != nil {
			rows.Close()
			return 0, fmt.Errorf("reconcile unread: scan: %w", err)
		}
		row.accountID = s.accountID
		changed = append(changed, row.proto())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("reconcile unread: %w", err)
	}
	for _, chat := range changed {
		if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("reconcile unread: commit: %w", err)
	}
	return len(changed), nil
}

// ListChats returns one page of chats, newest activity first.
func (s *Store) ListChats(ctx context.Context, opts ListChatsOptions) ([]*connectorv1.Chat, string, error) {
	limit := validatePageSize(opts.Limit)
	cursor, err := decodeCursor(opts.Cursor)
	if err != nil {
		return nil, "", err
	}
	var cursorAt *time.Time
	var cursorID string
	if cursor != nil {
		value := cursor.time()
		cursorAt = &value
		cursorID = cursor.I
	}
	kindFilter := ""
	if opts.Kind != connectorv1.ChatKind_CHAT_KIND_UNSPECIFIED {
		kindFilter = chatKindName(opts.Kind)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT `+chatColumns+`
		FROM whatsapp_chats
		WHERE account_id = $1
		  AND ($2 = '' OR strpos(lower(title), lower($2)) > 0)
		  AND ($3 = '' OR kind = $3)
		  AND (NOT $4 OR unread > 0)
		  AND ($5::timestamptz IS NULL OR
		       (COALESCE(last_message_at, to_timestamp(0)), chat_id) < ($5, $6))
		ORDER BY COALESCE(last_message_at, to_timestamp(0)) DESC, chat_id DESC
		LIMIT $7`,
		s.accountID, opts.Query, kindFilter, opts.UnreadOnly, cursorAt, cursorID, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("list chats: %w", err)
	}
	defer rows.Close()

	chats := make([]*connectorv1.Chat, 0, limit+1)
	var scanned []chatRow
	for rows.Next() {
		row, err := scanChatRow(rows)
		if err != nil {
			return nil, "", fmt.Errorf("scan chat: %w", err)
		}
		row.accountID = s.accountID
		scanned = append(scanned, row)
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("iterate chats: %w", err)
	}

	next := ""
	if len(scanned) > limit {
		last := scanned[limit-1]
		at := time.Unix(0, 0).UTC()
		if last.lastMessageAt != nil {
			at = *last.lastMessageAt
		}
		next = encodeCursor(at, last.chatID)
		scanned = scanned[:limit]
	}
	for i := range scanned {
		chats = append(chats, scanned[i].proto())
	}
	return chats, next, nil
}

// ListDirectChats returns every mirrored direct chat with its title and all
// JID aliases that resolve to it.
func (s *Store) ListDirectChats(ctx context.Context) ([]DirectChat, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.native_jid, c.title,
		       COALESCE(
		           array_agg(a.alias_jid ORDER BY a.alias_jid)
		               FILTER (WHERE a.alias_jid IS NOT NULL),
		           '{}'
		       )
		FROM whatsapp_chats c
		LEFT JOIN whatsapp_chat_aliases a
		  ON a.account_id = c.account_id AND a.chat_id = c.chat_id
		WHERE c.account_id = $1 AND c.kind = 'direct'
		GROUP BY c.chat_id, c.native_jid, c.title
		ORDER BY c.native_jid`, s.accountID)
	if err != nil {
		return nil, fmt.Errorf("list direct chats: %w", err)
	}
	defer rows.Close()

	chats := make([]DirectChat, 0)
	for rows.Next() {
		var chat DirectChat
		if err := rows.Scan(&chat.NativeJID, &chat.Title, &chat.Aliases); err != nil {
			return nil, fmt.Errorf("list direct chats: scan: %w", err)
		}
		chats = append(chats, chat)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list direct chats: iterate: %w", err)
	}
	return chats, nil
}

// GetChat returns one chat from the mirror.
func (s *Store) GetChat(ctx context.Context, chatID string) (*connectorv1.Chat, string, error) {
	row, err := scanChatRow(s.pool.QueryRow(ctx, `
		SELECT `+chatColumns+` FROM whatsapp_chats
		WHERE account_id = $1 AND chat_id = $2`, s.accountID, chatID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrChatNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("get chat: %w", err)
	}
	row.accountID = s.accountID
	return row.proto(), row.nativeJID, nil
}

// ResetUnread marks a chat as read locally and emits chat.updated.
func (s *Store) ResetUnread(ctx context.Context, chatID string) (*connectorv1.Chat, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("reset unread: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	row, err := scanChatRow(tx.QueryRow(ctx, `
		UPDATE whatsapp_chats SET unread = 0, updated_at = now()
		WHERE account_id = $1 AND chat_id = $2
		RETURNING `+chatColumns, s.accountID, chatID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrChatNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reset unread: %w", err)
	}
	row.accountID = s.accountID
	chat := row.proto()
	if err := s.outbox.AppendWith(ctx, tx, chatUpdatedEvent(chat)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("reset unread: commit: %w", err)
	}
	return chat, nil
}

func chatUpdatedEvent(chat *connectorv1.Chat) *connectorv1.Event {
	return &connectorv1.Event{
		Type: connectorv1.EventType_EVENT_TYPE_CHAT_UPDATED,
		Payload: &connectorv1.Event_ChatUpdated{
			ChatUpdated: &connectorv1.ChatUpdate{Chat: chat},
		},
	}
}
