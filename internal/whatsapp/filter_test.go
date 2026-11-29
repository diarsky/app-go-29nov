package whatsapp

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestFilterMessageAcceptsIncomingPersonalText(t *testing.T) {
	sender := types.NewJID("628123456789", types.DefaultUserServer)
	timestamp := time.Date(2026, time.November, 29, 10, 30, 0, 0, time.FixedZone("test", 3600))
	event := &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: sender, Sender: sender},
			ID:            "message-1",
			Type:          "text",
			PushName:      "Budi",
			Timestamp:     timestamp,
		},
		Message: &waE2E.Message{Conversation: proto.String("  Halo  ")},
	}

	got, ok := FilterMessage(event)
	if !ok {
		t.Fatal("expected personal text message to pass the filter")
	}
	if got.Text != "  Halo  " || got.Type != "text" || got.JID != sender.String() {
		t.Fatalf("unexpected filtered message: %#v", got)
	}
	if !got.Timestamp.Equal(timestamp) {
		t.Fatalf("timestamp = %v, want %v", got.Timestamp, timestamp)
	}
}

func TestFilterMessageRejectsOutOfScopeAndSystemMessages(t *testing.T) {
	direct := types.NewJID("628123456789", types.DefaultUserServer)
	group := types.NewJID("12345", types.GroupServer)
	status := types.NewJID("status", types.BroadcastServer)
	base := func(chat types.JID, message *waE2E.Message) *events.Message {
		return &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{Chat: chat, Sender: direct},
				ID:            "message-1",
			},
			Message: message,
		}
	}
	tests := []struct {
		name  string
		event *events.Message
	}{
		{name: "group", event: base(group, &waE2E.Message{Conversation: proto.String("group")})},
		{name: "status broadcast", event: base(status, &waE2E.Message{Conversation: proto.String("status")})},
		{name: "from me", event: &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{Chat: direct, Sender: direct, IsFromMe: true},
				ID:            "message-1",
			},
			Message: &waE2E.Message{Conversation: proto.String("outgoing")},
		}},
		{name: "protocol", event: base(direct, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{}})},
		{name: "sender key distribution", event: base(direct, &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}})},
		{name: "missing message", event: &events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: direct}, ID: "message-1"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, ok := FilterMessage(test.event); ok {
				t.Fatal("message should have been rejected")
			}
		})
	}
}
