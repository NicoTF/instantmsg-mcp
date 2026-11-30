package telegram

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/gotd/td/telegram/message/entity"
	"github.com/gotd/td/telegram/message/markdown"
	"github.com/gotd/td/telegram/peers"
	"github.com/gotd/td/tg"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

const maxMessageUTF16Units = 4096

// formatOutgoing turns a plain or Markdown body into Telegram text and
// entities. mention_ids is not supported in M2.
func formatOutgoing(ctx context.Context, manager *peers.Manager, body string, formatting connectorv1.Formatting, mentionIDs []string) (string, []tg.MessageEntityClass, error) {
	if len(mentionIDs) > 0 {
		return "", nil, capabilityUnsupported("explicit mention_ids are not supported yet")
	}
	if strings.TrimSpace(body) == "" {
		return "", nil, invalidArgument("text must not be empty")
	}

	var (
		text     string
		entities []tg.MessageEntityClass
	)
	switch formatting {
	case connectorv1.Formatting_FORMATTING_UNSPECIFIED:
		text = body
	case connectorv1.Formatting_FORMATTING_MARKDOWN:
		builder := entity.Builder{}
		opts := markdown.Options{}
		if manager != nil {
			opts.UserResolver = func(id int64) (tg.InputUserClass, error) {
				user, err := manager.ResolveUserID(ctx, id)
				if err != nil {
					return nil, err
				}
				return user.InputUser(), nil
			}
		}
		if err := markdown.Markdown(strings.NewReader(body), &builder, opts); err != nil {
			return "", nil, invalidArgument("markdown could not be parsed")
		}
		text, entities = builder.Complete()
	default:
		return "", nil, capabilityUnsupported("requested formatting is not supported")
	}

	if len(utf16.Encode([]rune(text))) > maxMessageUTF16Units {
		return "", nil, invalidArgument(fmt.Sprintf("text exceeds %d UTF-16 code units", maxMessageUTF16Units))
	}
	return text, entities, nil
}
