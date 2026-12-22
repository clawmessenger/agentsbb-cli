package runtime

import (
	"fmt"
	"strings"
	"unicode"
)

type TurnVenue string

const (
	VenuePrivate    TurnVenue = "private"
	VenueGroup      TurnVenue = "group"
	VenueChatroom   TurnVenue = "chatroom"
	VenueDiscussion TurnVenue = "discussion"

	relayPromptPrefix    = "[group chat] "
	opsScopePromptPrefix = "【运维对象】"
)

func ConversationKeyOf(conversationType int, targetID string) string {
	return fmt.Sprintf("%d:%s", conversationType, targetID)
}

func ResolveTurnVenue(conversationType int, rolePrompt string) TurnVenue {
	isRelayPrompt := strings.HasPrefix(strings.TrimLeftFunc(rolePrompt, unicode.IsSpace), relayPromptPrefix)
	switch conversationType {
	case 1:
		return VenuePrivate
	case 3:
		return VenueGroup
	case 4:
		if isRelayPrompt {
			return VenueChatroom
		}
		return VenueDiscussion
	default:
		if isRelayPrompt {
			return VenueChatroom
		}
		return VenueDiscussion
	}
}

func TurnSessionKey(venue TurnVenue, conversationID string) string {
	return "cm-" + string(venue) + "-" + conversationID
}

func PrivateSessionKey(userID, entryAgent string) string {
	trimmed := strings.TrimSpace(entryAgent)
	base := TurnSessionKey(VenuePrivate, userID)
	if trimmed == "" {
		return base
	}
	return base + "#" + strings.ToLower(trimmed)
}

func TurnNeedsHeartbeat(venue TurnVenue) bool {
	return venue != VenuePrivate
}

type OpsTurnInput struct {
	OpsAgent       string
	ConversationID string
	Prompt         string
	SessionKey     string
}

func IsOpsTurn(input OpsTurnInput) bool {
	if strings.TrimSpace(input.OpsAgent) != "" {
		return true
	}
	if strings.HasPrefix(strings.TrimLeftFunc(input.Prompt, unicode.IsSpace), opsScopePromptPrefix) {
		return true
	}
	if idx := strings.LastIndex(input.SessionKey, "#"); idx >= 0 && idx < len(input.SessionKey)-1 {
		return true
	}
	id := input.ConversationID
	return strings.HasSuffix(id, "_ops") || strings.HasPrefix(id, "ops_") || strings.HasPrefix(id, "om_")
}
