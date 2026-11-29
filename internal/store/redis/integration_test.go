package redis

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

func TestRedisStoreRoundTrip(t *testing.T) {
	address := os.Getenv("WHATSAPP_GATEWAY_TEST_REDIS_URL")
	if address == "" {
		t.Skip("set WHATSAPP_GATEWAY_TEST_REDIS_URL to a disposable Redis database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, address)
	if err != nil {
		t.Fatal(err)
	}

	deviceStore := NewStore(client)
	if err := deviceStore.DeleteDevice(ctx, nil); err != nil {
		t.Fatalf("clear disposable Redis database: %v", err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cleanupCancel()
		if err := deviceStore.DeleteDevice(cleanupCtx, nil); err != nil {
			t.Errorf("clean up disposable Redis database: %v", err)
		}
		if err := client.Close(); err != nil {
			t.Errorf("close disposable Redis client: %v", err)
		}
	}()

	device, err := deviceStore.GetFirstDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	jid, err := types.ParseJID("628123456789:3@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	device.ID = &jid
	if err := device.Save(ctx); err != nil {
		t.Fatal(err)
	}
	restored, err := NewStore(client).GetFirstDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID == nil || restored.ID.String() != jid.String() ||
		!bytes.Equal(restored.NoiseKey.Priv[:], device.NoiseKey.Priv[:]) {
		t.Fatal("persisted device did not round-trip")
	}

	session := []byte{1, 2, 3, 4}
	if err := device.Sessions.PutSession(ctx, "628111:1", session); err != nil {
		t.Fatal(err)
	}
	gotSession, err := device.Sessions.GetSession(ctx, "628111:1")
	if err != nil || !bytes.Equal(gotSession, session) {
		t.Fatalf("session round-trip = %v, %v", gotSession, err)
	}
	preKeys, err := device.PreKeys.GetOrGenPreKeys(ctx, 3)
	if err != nil || len(preKeys) != 3 {
		t.Fatalf("generate prekeys = %d, %v", len(preKeys), err)
	}
	if count, err := device.PreKeys.UploadedPreKeyCount(ctx); err != nil || count != 0 {
		t.Fatalf("uploaded prekey count = %d, %v", count, err)
	}
	if err := device.PreKeys.MarkPreKeysAsUploaded(ctx, preKeys[2].KeyID); err != nil {
		t.Fatal(err)
	}
	if count, err := device.PreKeys.UploadedPreKeyCount(ctx); err != nil || count != 3 {
		t.Fatalf("uploaded prekey count after mark = %d, %v", count, err)
	}

	var hash [128]byte
	hash[0] = 9
	if err := device.AppState.PutAppStateVersion(ctx, "regular", 4, hash); err != nil {
		t.Fatal(err)
	}
	version, restoredHash, err := device.AppState.GetAppStateVersion(ctx, "regular")
	if err != nil || version != 4 || restoredHash != hash {
		t.Fatalf("app state version round-trip = %d, %v", version, err)
	}
	if err := device.AppStateKeys.PutAppStateSyncKey(ctx, []byte("sync-key"), store.AppStateSyncKey{
		Data: []byte("key-data"), Timestamp: 10,
	}); err != nil {
		t.Fatal(err)
	}
	latestKeyID, err := device.AppStateKeys.GetLatestAppStateSyncKeyID(ctx)
	if err != nil || string(latestKeyID) != "sync-key" {
		t.Fatalf("latest app state sync key ID = %q, %v", latestKeyID, err)
	}

	contactJID := types.NewJID("628123456789", types.DefaultUserServer)
	if _, _, err := device.Contacts.PutPushName(ctx, contactJID, "Budi"); err != nil {
		t.Fatal(err)
	}
	contact, err := device.Contacts.GetContact(ctx, contactJID)
	if err != nil || !contact.Found || contact.PushName != "Budi" {
		t.Fatalf("contact round-trip = %#v, %v", contact, err)
	}

	pn, _ := types.ParseJID("628111@s.whatsapp.net")
	lid, _ := types.ParseJID("12345@lid")
	if err := device.Sessions.PutSession(ctx, "628111:1", session); err != nil {
		t.Fatal(err)
	}
	if err := device.Identities.PutIdentity(ctx, "628111:1", [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := device.Sessions.MigratePNToLID(ctx, pn, lid); err != nil {
		t.Fatal(err)
	}
	lidAddress := lid.SignalAddressUser() + ":1"
	migrated, err := device.Sessions.GetSession(ctx, lidAddress)
	if err != nil || !bytes.Equal(migrated, session) {
		t.Fatalf("migrated session = %v, %v", migrated, err)
	}
	trusted, err := device.Identities.IsTrustedIdentity(ctx, lidAddress, [32]byte{1})
	if err != nil || !trusted {
		t.Fatalf("migrated identity trusted = %t, %v", trusted, err)
	}

	dedup := NewDeduplicator(client)
	claimed, err := dedup.Claim(ctx, "message-123")
	if err != nil || !claimed {
		t.Fatalf("first dedup claim = %t, %v", claimed, err)
	}
	claimed, err = dedup.Claim(ctx, "message-123")
	if err != nil || claimed {
		t.Fatalf("duplicate dedup claim = %t, %v", claimed, err)
	}
}
