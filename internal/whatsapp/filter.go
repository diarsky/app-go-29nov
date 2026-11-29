package whatsapp

import (
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type PersonalMessage struct {
	MessageID   string    `json:"message_id"`
	From        string    `json:"from"`
	JID         string    `json:"jid"`
	PushName    string    `json:"push_name"`
	Type        string    `json:"type"`
	Text        string    `json:"text,omitempty"`
	IsForwarded bool      `json:"is_forwarded"`
	Timestamp   time.Time `json:"-"`
}

func FilterMessage(evt *events.Message) (PersonalMessage, bool) {
	if evt == nil || evt.Message == nil {
		return PersonalMessage{}, false
	}
	info := evt.Info
	if info.Chat.Server != types.DefaultUserServer || info.IsGroup || info.IsFromMe || info.ID == "" {
		return PersonalMessage{}, false
	}
	message := evt.Message
	if message.GetProtocolMessage() != nil || message.GetSenderKeyDistributionMessage() != nil {
		return PersonalMessage{}, false
	}

	result := PersonalMessage{
		MessageID: string(info.ID),
		From:      info.Sender.User,
		JID:       info.Sender.String(),
		PushName:  info.PushName,
		Type:      info.Type,
		Timestamp: info.Timestamp,
	}
	if result.Type == "" {
		result.Type = "unknown"
	}
	switch {
	case message.GetConversation() != "":
		result.Text = message.GetConversation()
		result.Type = "text"
	case message.GetExtendedTextMessage() != nil:
		result.Text = message.GetExtendedTextMessage().GetText()
		result.Type = "text"
	case message.GetImageMessage() != nil:
		result.Text = message.GetImageMessage().GetCaption()
		result.Type = "image"
	case message.GetVideoMessage() != nil:
		result.Text = message.GetVideoMessage().GetCaption()
		result.Type = "video"
	case message.GetDocumentMessage() != nil:
		result.Text = message.GetDocumentMessage().GetCaption()
		result.Type = "document"
	case message.GetAudioMessage() != nil:
		result.Type = "audio"
	case message.GetStickerMessage() != nil:
		result.Type = "sticker"
	}
	if contextInfo := getContextInfo(message); contextInfo != nil {
		result.IsForwarded = contextInfo.GetIsForwarded()
	}
	return result, true
}

func getContextInfo(message *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case message.GetExtendedTextMessage() != nil:
		return message.GetExtendedTextMessage().GetContextInfo()
	case message.GetImageMessage() != nil:
		return message.GetImageMessage().GetContextInfo()
	case message.GetVideoMessage() != nil:
		return message.GetVideoMessage().GetContextInfo()
	case message.GetDocumentMessage() != nil:
		return message.GetDocumentMessage().GetContextInfo()
	case message.GetAudioMessage() != nil:
		return message.GetAudioMessage().GetContextInfo()
	case message.GetStickerMessage() != nil:
		return message.GetStickerMessage().GetContextInfo()
	default:
		return nil
	}
}
