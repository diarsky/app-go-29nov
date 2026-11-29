package redis

import (
	"bytes"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestDeviceRecordRoundTrip(t *testing.T) {
	device := NewStore(nil).NewDevice()
	jid := types.NewJID("628123456789:3", types.DefaultUserServer)
	device.ID = &jid

	record, err := newDeviceRecord(device)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := record.device()
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID == nil || restored.ID.String() != jid.String() {
		t.Fatalf("restored ID = %v, want %v", restored.ID, jid)
	}
	if restored.RegistrationID != device.RegistrationID ||
		!bytes.Equal(restored.NoiseKey.Priv[:], device.NoiseKey.Priv[:]) ||
		!bytes.Equal(restored.IdentityKey.Priv[:], device.IdentityKey.Priv[:]) ||
		!bytes.Equal(restored.SignedPreKey.Priv[:], device.SignedPreKey.Priv[:]) {
		t.Fatal("restored cryptographic device data does not match")
	}
}
