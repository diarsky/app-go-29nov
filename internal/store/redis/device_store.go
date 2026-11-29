package redis

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	mathRand "math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"go.mau.fi/util/random"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const deviceInfoKey = "wa:device:info"

type Store struct {
	*store.NoopStore

	client goredis.Cmdable
	mu     sync.Mutex
}

func NewStore(client goredis.Cmdable) *Store {
	return &Store{NoopStore: &store.NoopStore{}, client: client}
}

type deviceRecord struct {
	ID                    string `json:"id"`
	LID                   string `json:"lid"`
	RegistrationID        uint32 `json:"registration_id"`
	NoisePrivate          []byte `json:"noise_private"`
	IdentityPrivate       []byte `json:"identity_private"`
	SignedPreKeyPrivate   []byte `json:"signed_prekey_private"`
	SignedPreKeyID        uint32 `json:"signed_prekey_id"`
	SignedPreKeySignature []byte `json:"signed_prekey_signature"`
	AdvSecretKey          []byte `json:"adv_secret_key"`
	Account               []byte `json:"account,omitempty"`
	Platform              string `json:"platform,omitempty"`
	BusinessName          string `json:"business_name,omitempty"`
	PushName              string `json:"push_name,omitempty"`
	LIDMigrationTimestamp int64  `json:"lid_migration_timestamp,omitempty"`
	CompanionMetaNonce    string `json:"companion_meta_nonce,omitempty"`
}

func (s *Store) GetFirstDevice(ctx context.Context) (*store.Device, error) {
	raw, err := s.client.Get(ctx, deviceInfoKey).Bytes()
	if errors.Is(err, goredis.Nil) {
		return s.NewDevice(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("load WhatsApp device from Redis: %w", err)
	}
	var record deviceRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("decode WhatsApp device from Redis: %w", err)
	}
	device, err := record.device()
	if err != nil {
		return nil, fmt.Errorf("restore WhatsApp device from Redis: %w", err)
	}
	s.initialize(device)
	return device, nil
}

func (s *Store) NewDevice() *store.Device {
	noiseKey := keys.NewKeyPair()
	identityKey := keys.NewKeyPair()
	device := &store.Device{
		Log:            waLog.Noop,
		NoiseKey:       noiseKey,
		IdentityKey:    identityKey,
		RegistrationID: mathRand.Uint32(),
		AdvSecretKey:   random.Bytes(32),
	}
	device.SignedPreKey = identityKey.CreateSignedPreKey(1)
	s.initialize(device)
	return device
}

func (s *Store) initialize(device *store.Device) {
	device.Log = waLog.Noop
	device.Container = s
	device.SetAllStores(s)
	device.LIDs = s
	device.Initialized = true
}

func (s *Store) PutDevice(ctx context.Context, device *store.Device) error {
	if device.ID == nil {
		return errors.New("device JID must be known before persisting the device")
	}
	record, err := newDeviceRecord(device)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode WhatsApp device: %w", err)
	}
	if err := s.client.Set(ctx, deviceInfoKey, encoded, 0).Err(); err != nil {
		return fmt.Errorf("persist WhatsApp device: %w", err)
	}
	s.initialize(device)
	return nil
}

func (s *Store) DeleteDevice(ctx context.Context, device *store.Device) error {
	iter := s.client.Scan(ctx, 0, "wa:*", 500).Iterator()
	var keysToDelete []string
	for iter.Next(ctx) {
		keysToDelete = append(keysToDelete, iter.Val())
		if len(keysToDelete) == 500 {
			if err := s.client.Del(ctx, keysToDelete...).Err(); err != nil {
				return fmt.Errorf("delete WhatsApp Redis keys: %w", err)
			}
			keysToDelete = keysToDelete[:0]
		}
	}
	if err := iter.Err(); err != nil {
		return fmt.Errorf("scan WhatsApp Redis keys: %w", err)
	}
	if len(keysToDelete) > 0 {
		if err := s.client.Del(ctx, keysToDelete...).Err(); err != nil {
			return fmt.Errorf("delete WhatsApp Redis keys: %w", err)
		}
	}
	return nil
}

func newDeviceRecord(device *store.Device) (deviceRecord, error) {
	if device.NoiseKey == nil || device.NoiseKey.Priv == nil ||
		device.IdentityKey == nil || device.IdentityKey.Priv == nil ||
		device.SignedPreKey == nil || device.SignedPreKey.Priv == nil ||
		device.SignedPreKey.Signature == nil {
		return deviceRecord{}, errors.New("WhatsApp device has incomplete cryptographic keys")
	}
	record := deviceRecord{
		ID: device.ID.String(), LID: device.LID.String(),
		RegistrationID: device.RegistrationID,
		NoisePrivate:   device.NoiseKey.Priv[:], IdentityPrivate: device.IdentityKey.Priv[:],
		SignedPreKeyPrivate: device.SignedPreKey.Priv[:], SignedPreKeyID: device.SignedPreKey.KeyID,
		SignedPreKeySignature: device.SignedPreKey.Signature[:], AdvSecretKey: device.AdvSecretKey,
		Platform: device.Platform, BusinessName: device.BusinessName, PushName: device.PushName,
		LIDMigrationTimestamp: device.LIDMigrationTimestamp, CompanionMetaNonce: device.CompanionMetaNonce,
	}
	if device.Account != nil {
		account, err := proto.Marshal(device.Account)
		if err != nil {
			return deviceRecord{}, fmt.Errorf("encode WhatsApp account details: %w", err)
		}
		record.Account = account
	}
	return record, nil
}

func (record deviceRecord) device() (*store.Device, error) {
	if len(record.NoisePrivate) != 32 || len(record.IdentityPrivate) != 32 ||
		len(record.SignedPreKeyPrivate) != 32 || len(record.SignedPreKeySignature) != 64 || len(record.AdvSecretKey) == 0 {
		return nil, errors.New("invalid cryptographic key lengths in device record")
	}
	jid, err := types.ParseJID(record.ID)
	if err != nil {
		return nil, fmt.Errorf("parse device JID: %w", err)
	}
	lid := types.EmptyJID
	if record.LID != "" {
		lid, err = types.ParseJID(record.LID)
		if err != nil {
			return nil, fmt.Errorf("parse device LID: %w", err)
		}
	}
	noiseKey := keys.NewKeyPairFromPrivateKey(*(*[32]byte)(record.NoisePrivate))
	identityKey := keys.NewKeyPairFromPrivateKey(*(*[32]byte)(record.IdentityPrivate))
	signedPreKey := &keys.PreKey{
		KeyPair: *keys.NewKeyPairFromPrivateKey(*(*[32]byte)(record.SignedPreKeyPrivate)),
		KeyID:   record.SignedPreKeyID,
	}
	signature := *(*[64]byte)(record.SignedPreKeySignature)
	signedPreKey.Signature = &signature
	device := &store.Device{
		Log: waLog.Noop, ID: &jid, LID: lid, RegistrationID: record.RegistrationID,
		NoiseKey: noiseKey, IdentityKey: identityKey, SignedPreKey: signedPreKey,
		AdvSecretKey: record.AdvSecretKey, Platform: record.Platform,
		BusinessName: record.BusinessName, PushName: record.PushName,
		LIDMigrationTimestamp: record.LIDMigrationTimestamp, CompanionMetaNonce: record.CompanionMetaNonce,
	}
	if len(record.Account) > 0 {
		device.Account = &waAdv.ADVSignedDeviceIdentity{}
		if err := proto.Unmarshal(record.Account, device.Account); err != nil {
			return nil, fmt.Errorf("decode account details: %w", err)
		}
	}
	return device, nil
}

func (s *Store) PutIdentity(ctx context.Context, address string, key [32]byte) error {
	return s.client.Set(ctx, "wa:identities:"+encode(address), key[:], 0).Err()
}

func (s *Store) DeleteIdentity(ctx context.Context, address string) error {
	return s.client.Del(ctx, "wa:identities:"+encode(address)).Err()
}

func (s *Store) DeleteAllIdentities(ctx context.Context, phone string) error {
	return s.deleteMatching(ctx, "wa:identities:*", phone)
}

func (s *Store) IsTrustedIdentity(ctx context.Context, address string, key [32]byte) (bool, error) {
	saved, err := s.client.Get(ctx, "wa:identities:"+encode(address)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return len(saved) == len(key) && string(saved) == string(key[:]), nil
}

func (s *Store) GetSession(ctx context.Context, address string) ([]byte, error) {
	data, err := s.client.Get(ctx, "wa:sessions:"+encode(address)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	return data, err
}

func (s *Store) HasSession(ctx context.Context, address string) (bool, error) {
	count, err := s.client.Exists(ctx, "wa:sessions:"+encode(address)).Result()
	return count > 0, err
}

func (s *Store) GetManySessions(ctx context.Context, addresses []string) (map[string][]byte, error) {
	result := make(map[string][]byte, len(addresses))
	if len(addresses) == 0 {
		return result, nil
	}
	keys := make([]string, len(addresses))
	for i, address := range addresses {
		keys[i] = "wa:sessions:" + encode(address)
	}
	values, err := s.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		if value != nil {
			switch item := value.(type) {
			case string:
				result[addresses[i]] = []byte(item)
			case []byte:
				result[addresses[i]] = item
			}
		}
	}
	return result, nil
}

func (s *Store) PutSession(ctx context.Context, address string, session []byte) error {
	return s.client.Set(ctx, "wa:sessions:"+encode(address), session, 0).Err()
}

func (s *Store) PutManySessions(ctx context.Context, sessions map[string][]byte) error {
	if len(sessions) == 0 {
		return nil
	}
	pipe := s.client.Pipeline()
	for address, session := range sessions {
		pipe.Set(ctx, "wa:sessions:"+encode(address), session, 0)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, address string) error {
	return s.client.Del(ctx, "wa:sessions:"+encode(address)).Err()
}

func (s *Store) DeleteAllSessions(ctx context.Context, phone string) error {
	return s.deleteMatching(ctx, "wa:sessions:*", phone)
}

func (s *Store) MigratePNToLID(ctx context.Context, pn, lid types.JID) error {
	for _, prefix := range []string{"wa:sessions:", "wa:identities:"} {
		iter := s.client.Scan(ctx, 0, prefix+"*", 500).Iterator()
		for iter.Next(ctx) {
			oldKey := iter.Val()
			addressBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(oldKey, prefix))
			if err != nil {
				return fmt.Errorf("decode address key %q: %w", oldKey, err)
			}
			address := string(addressBytes)
			pnAddress := pn.SignalAddressUser() + ":"
			if !strings.HasPrefix(address, pnAddress) {
				continue
			}
			value, err := s.client.Get(ctx, oldKey).Bytes()
			if errors.Is(err, goredis.Nil) {
				continue
			}
			if err != nil {
				return err
			}
			newAddress := lid.SignalAddressUser() + strings.TrimPrefix(address, pn.SignalAddressUser())
			pipe := s.client.Pipeline()
			pipe.Set(ctx, prefix+encode(newAddress), value, 0)
			pipe.Del(ctx, oldKey)
			if _, err := pipe.Exec(ctx); err != nil {
				return fmt.Errorf("migrate address %s to LID: %w", address, err)
			}
		}
		if err := iter.Err(); err != nil {
			return err
		}
	}
	return nil
}

type preKeyRecord struct {
	Private  []byte `json:"private"`
	Uploaded bool   `json:"uploaded"`
}

func (s *Store) nextPreKeyID(ctx context.Context) (uint32, error) {
	value, err := s.client.Incr(ctx, "wa:prekeys:next_id").Uint64()
	if err != nil {
		return 0, err
	}
	if value > uint64(^uint32(0)) {
		return 0, errors.New("prekey ID space exhausted")
	}
	return uint32(value), nil
}

func (s *Store) storePreKey(ctx context.Context, id uint32, uploaded bool) (*keys.PreKey, error) {
	key := keys.NewPreKey(id)
	encoded, err := json.Marshal(preKeyRecord{Private: key.Priv[:], Uploaded: uploaded})
	if err != nil {
		return nil, err
	}
	if err := s.client.HSet(ctx, "wa:prekeys:data", strconv.FormatUint(uint64(id), 10), encoded).Err(); err != nil {
		return nil, err
	}
	return key, nil
}

func (s *Store) GetOrGenPreKeys(ctx context.Context, count uint32) ([]*keys.PreKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rawKeys, err := s.client.HGetAll(ctx, "wa:prekeys:data").Result()
	if err != nil {
		return nil, err
	}
	type entry struct {
		id     uint32
		record preKeyRecord
	}
	entries := make([]entry, 0, len(rawKeys))
	for rawID, raw := range rawKeys {
		id, err := strconv.ParseUint(rawID, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid stored prekey ID %q: %w", rawID, err)
		}
		var record preKeyRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return nil, fmt.Errorf("decode prekey %s: %w", rawID, err)
		}
		entries = append(entries, entry{uint32(id), record})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].id < entries[j].id })
	result := make([]*keys.PreKey, 0, count)
	for _, entry := range entries {
		if !entry.record.Uploaded && uint32(len(result)) < count {
			preKey, err := restorePreKey(entry.id, entry.record.Private)
			if err != nil {
				return nil, err
			}
			result = append(result, preKey)
		}
	}
	for uint32(len(result)) < count {
		id, err := s.nextPreKeyID(ctx)
		if err != nil {
			return nil, err
		}
		preKey, err := s.storePreKey(ctx, id, false)
		if err != nil {
			return nil, err
		}
		result = append(result, preKey)
	}
	return result, nil
}

func (s *Store) GenOnePreKey(ctx context.Context) (*keys.PreKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.nextPreKeyID(ctx)
	if err != nil {
		return nil, err
	}
	return s.storePreKey(ctx, id, true)
}

func (s *Store) GetPreKey(ctx context.Context, id uint32) (*keys.PreKey, error) {
	raw, err := s.client.HGet(ctx, "wa:prekeys:data", strconv.FormatUint(uint64(id), 10)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record preKeyRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return nil, err
	}
	return restorePreKey(id, record.Private)
}

func restorePreKey(id uint32, private []byte) (*keys.PreKey, error) {
	if len(private) != 32 {
		return nil, fmt.Errorf("invalid private key length for prekey %d", id)
	}
	return &keys.PreKey{KeyPair: *keys.NewKeyPairFromPrivateKey(*(*[32]byte)(private)), KeyID: id}, nil
}

func (s *Store) RemovePreKey(ctx context.Context, id uint32) error {
	return s.client.HDel(ctx, "wa:prekeys:data", strconv.FormatUint(uint64(id), 10)).Err()
}

func (s *Store) MarkPreKeysAsUploaded(ctx context.Context, upToID uint32) error {
	rawKeys, err := s.client.HGetAll(ctx, "wa:prekeys:data").Result()
	if err != nil {
		return err
	}
	pipe := s.client.Pipeline()
	for rawID, raw := range rawKeys {
		id, err := strconv.ParseUint(rawID, 10, 32)
		if err != nil {
			return fmt.Errorf("invalid stored prekey ID %q: %w", rawID, err)
		}
		if uint32(id) > upToID {
			continue
		}
		var record preKeyRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return fmt.Errorf("decode prekey %s: %w", rawID, err)
		}
		record.Uploaded = true
		encoded, err := json.Marshal(record)
		if err != nil {
			return err
		}
		pipe.HSet(ctx, "wa:prekeys:data", rawID, encoded)
	}
	_, err = pipe.Exec(ctx)
	return err
}

func (s *Store) UploadedPreKeyCount(ctx context.Context) (int, error) {
	rawKeys, err := s.client.HGetAll(ctx, "wa:prekeys:data").Result()
	if err != nil {
		return 0, err
	}
	count := 0
	for id, raw := range rawKeys {
		var record preKeyRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return 0, fmt.Errorf("decode prekey %s: %w", id, err)
		}
		if record.Uploaded {
			count++
		}
	}
	return count, nil
}

func (s *Store) PutAppStateSyncKey(ctx context.Context, id []byte, key store.AppStateSyncKey) error {
	old, err := s.GetAppStateSyncKey(ctx, id)
	if err != nil {
		return err
	}
	if old != nil && old.Timestamp >= key.Timestamp {
		return nil
	}
	raw, err := json.Marshal(key)
	if err != nil {
		return err
	}
	return s.client.HSet(ctx, "wa:appstate:sync", encodeBytes(id), raw).Err()
}

func (s *Store) GetAppStateSyncKey(ctx context.Context, id []byte) (*store.AppStateSyncKey, error) {
	raw, err := s.client.HGet(ctx, "wa:appstate:sync", encodeBytes(id)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var key store.AppStateSyncKey
	if err := json.Unmarshal([]byte(raw), &key); err != nil {
		return nil, err
	}
	return &key, nil
}

func (s *Store) GetLatestAppStateSyncKeyID(ctx context.Context) ([]byte, error) {
	keysByID, err := s.client.HGetAll(ctx, "wa:appstate:sync").Result()
	if err != nil {
		return nil, err
	}
	var latestID []byte
	var latestTimestamp int64
	for id, raw := range keysByID {
		var key store.AppStateSyncKey
		if err := json.Unmarshal([]byte(raw), &key); err != nil {
			return nil, err
		}
		if latestID == nil || key.Timestamp > latestTimestamp {
			decoded, decodeErr := base64.RawURLEncoding.DecodeString(id)
			if decodeErr != nil {
				return nil, decodeErr
			}
			latestID, latestTimestamp = decoded, key.Timestamp
		}
	}
	return latestID, nil
}

func (s *Store) GetAllAppStateSyncKeys(ctx context.Context) ([]*store.AppStateSyncKey, error) {
	keysByID, err := s.client.HGetAll(ctx, "wa:appstate:sync").Result()
	if err != nil {
		return nil, err
	}
	result := make([]*store.AppStateSyncKey, 0, len(keysByID))
	for _, raw := range keysByID {
		var key store.AppStateSyncKey
		if err := json.Unmarshal([]byte(raw), &key); err != nil {
			return nil, err
		}
		result = append(result, &key)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Timestamp > result[j].Timestamp })
	return result, nil
}

type appStateVersion struct {
	Version uint64    `json:"version"`
	Hash    [128]byte `json:"hash"`
}

func (s *Store) PutAppStateVersion(ctx context.Context, name string, version uint64, hash [128]byte) error {
	raw, err := json.Marshal(appStateVersion{Version: version, Hash: hash})
	if err != nil {
		return err
	}
	return s.client.Set(ctx, "wa:appstate:version:"+encode(name), raw, 0).Err()
}

func (s *Store) GetAppStateVersion(ctx context.Context, name string) (uint64, [128]byte, error) {
	raw, err := s.client.Get(ctx, "wa:appstate:version:"+encode(name)).Result()
	if errors.Is(err, goredis.Nil) {
		return 0, [128]byte{}, nil
	}
	if err != nil {
		return 0, [128]byte{}, err
	}
	var version appStateVersion
	if err := json.Unmarshal([]byte(raw), &version); err != nil {
		return 0, [128]byte{}, err
	}
	return version.Version, version.Hash, nil
}

func (s *Store) DeleteAppStateVersion(ctx context.Context, name string) error {
	return s.client.Del(ctx, "wa:appstate:version:"+encode(name)).Err()
}

func (s *Store) PutAppStateMutationMACs(ctx context.Context, name string, version uint64, mutations []store.AppStateMutationMAC) error {
	pipe := s.client.Pipeline()
	key := "wa:appstate:macs:" + encode(name)
	for _, mutation := range mutations {
		field := encodeBytes(mutation.IndexMAC)
		oldRaw, err := s.client.HGet(ctx, key, field).Result()
		if err != nil && !errors.Is(err, goredis.Nil) {
			return err
		}
		if err == nil {
			var old struct {
				Version uint64 `json:"version"`
			}
			if err := json.Unmarshal([]byte(oldRaw), &old); err != nil {
				return err
			}
			if old.Version >= version {
				continue
			}
		}
		raw, err := json.Marshal(struct {
			Version uint64 `json:"version"`
			Value   []byte `json:"value"`
		}{version, mutation.ValueMAC})
		if err != nil {
			return err
		}
		pipe.HSet(ctx, key, field, raw)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) DeleteAppStateMutationMACs(ctx context.Context, name string, indexMACs [][]byte) error {
	if len(indexMACs) == 0 {
		return nil
	}
	fields := make([]string, len(indexMACs))
	for i, indexMAC := range indexMACs {
		fields[i] = encodeBytes(indexMAC)
	}
	return s.client.HDel(ctx, "wa:appstate:macs:"+encode(name), fields...).Err()
}

func (s *Store) GetAppStateMutationMAC(ctx context.Context, name string, indexMAC []byte) ([]byte, error) {
	raw, err := s.client.HGet(ctx, "wa:appstate:macs:"+encode(name), encodeBytes(indexMAC)).Result()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var mutation struct {
		Value []byte `json:"value"`
	}
	if err := json.Unmarshal([]byte(raw), &mutation); err != nil {
		return nil, err
	}
	return mutation.Value, nil
}

func (s *Store) PutPushName(ctx context.Context, user types.JID, pushName string) (bool, string, error) {
	return s.putContactField(ctx, user, "push_name", pushName)
}

func (s *Store) PutBusinessName(ctx context.Context, user types.JID, businessName string) (bool, string, error) {
	return s.putContactField(ctx, user, "business_name", businessName)
}

func (s *Store) putContactField(ctx context.Context, user types.JID, field, value string) (bool, string, error) {
	key := "wa:contacts:" + encode(user.String())
	old, err := s.client.HGet(ctx, key, field).Result()
	if err != nil && !errors.Is(err, goredis.Nil) {
		return false, "", err
	}
	if old == value {
		return false, old, nil
	}
	return true, old, s.client.HSet(ctx, key, field, value).Err()
}

func (s *Store) PutContactName(ctx context.Context, user types.JID, fullName, firstName string) error {
	return s.client.HSet(ctx, "wa:contacts:"+encode(user.String()), "full_name", fullName, "first_name", firstName).Err()
}

func (s *Store) PutAllContactNames(ctx context.Context, contacts []store.ContactEntry) error {
	pipe := s.client.Pipeline()
	for _, contact := range contacts {
		pipe.HSet(ctx, "wa:contacts:"+encode(contact.JID.String()), "full_name", contact.FullName, "first_name", contact.FirstName)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) PutManyRedactedPhones(ctx context.Context, entries []store.RedactedPhoneEntry) error {
	pipe := s.client.Pipeline()
	for _, entry := range entries {
		pipe.HSet(ctx, "wa:contacts:"+encode(entry.JID.String()), "redacted_phone", entry.RedactedPhone)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) GetContact(ctx context.Context, user types.JID) (types.ContactInfo, error) {
	fields, err := s.client.HGetAll(ctx, "wa:contacts:"+encode(user.String())).Result()
	if err != nil {
		return types.ContactInfo{}, err
	}
	return contactInfo(fields), nil
}

func (s *Store) GetAllContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error) {
	result := make(map[types.JID]types.ContactInfo)
	iter := s.client.Scan(ctx, 0, "wa:contacts:*", 500).Iterator()
	for iter.Next(ctx) {
		encodedJID := iter.Val()[len("wa:contacts:"):]
		jidString, err := base64.RawURLEncoding.DecodeString(encodedJID)
		if err != nil {
			return nil, err
		}
		jid, err := types.ParseJID(string(jidString))
		if err != nil {
			return nil, err
		}
		fields, err := s.client.HGetAll(ctx, iter.Val()).Result()
		if err != nil {
			return nil, err
		}
		result[jid] = contactInfo(fields)
	}
	return result, iter.Err()
}

func contactInfo(fields map[string]string) types.ContactInfo {
	return types.ContactInfo{
		Found: len(fields) > 0, FirstName: fields["first_name"], FullName: fields["full_name"],
		PushName: fields["push_name"], BusinessName: fields["business_name"],
		RedactedPhone: fields["redacted_phone"],
	}
}

func (s *Store) PutMutedUntil(ctx context.Context, chat types.JID, mutedUntil time.Time) error {
	value := int64(0)
	if mutedUntil == store.MutedForever {
		value = -1
	} else if !mutedUntil.IsZero() {
		value = mutedUntil.Unix()
	}
	return s.client.HSet(ctx, "wa:chatsettings:"+encode(chat.String()), "muted_until", value).Err()
}

func (s *Store) PutPinned(ctx context.Context, chat types.JID, pinned bool) error {
	return s.client.HSet(ctx, "wa:chatsettings:"+encode(chat.String()), "pinned", pinned).Err()
}

func (s *Store) PutArchived(ctx context.Context, chat types.JID, archived bool) error {
	return s.client.HSet(ctx, "wa:chatsettings:"+encode(chat.String()), "archived", archived).Err()
}

func (s *Store) PutWASARootSecretID(ctx context.Context, chat types.JID, id types.MessageID) error {
	return s.client.HSet(ctx, "wa:chatsettings:"+encode(chat.String()), "root_secret_id", string(id)).Err()
}

func (s *Store) GetWASARootSecretID(ctx context.Context, chat types.JID) (types.MessageID, error) {
	id, err := s.client.HGet(ctx, "wa:chatsettings:"+encode(chat.String()), "root_secret_id").Result()
	if errors.Is(err, goredis.Nil) {
		return "", nil
	}
	return types.MessageID(id), err
}

func (s *Store) GetChatSettings(ctx context.Context, chat types.JID) (types.LocalChatSettings, error) {
	fields, err := s.client.HGetAll(ctx, "wa:chatsettings:"+encode(chat.String())).Result()
	if err != nil {
		return types.LocalChatSettings{}, err
	}
	settings := types.LocalChatSettings{Found: len(fields) > 0}
	if mutedUntil, ok := fields["muted_until"]; ok {
		value, err := strconv.ParseInt(mutedUntil, 10, 64)
		if err != nil {
			return types.LocalChatSettings{}, fmt.Errorf("decode muted chat setting: %w", err)
		}
		switch {
		case value == -1:
			settings.MutedUntil = store.MutedForever
		case value > 0:
			settings.MutedUntil = time.Unix(value, 0).UTC()
		}
	}
	if pinned, ok := fields["pinned"]; ok {
		settings.Pinned, err = strconv.ParseBool(pinned)
		if err != nil {
			return types.LocalChatSettings{}, fmt.Errorf("decode pinned chat setting: %w", err)
		}
	}
	if archived, ok := fields["archived"]; ok {
		settings.Archived, err = strconv.ParseBool(archived)
		if err != nil {
			return types.LocalChatSettings{}, fmt.Errorf("decode archived chat setting: %w", err)
		}
	}
	return settings, nil
}

func (s *Store) PutLIDMapping(ctx context.Context, lid, jid types.JID) error {
	pipe := s.client.Pipeline()
	pipe.Set(ctx, "wa:lids:lid:"+encode(lid.User), jid.User, 0)
	pipe.Set(ctx, "wa:lids:pn:"+encode(jid.User), lid.User, 0)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) PutManyLIDMappings(ctx context.Context, mappings []store.LIDMapping) error {
	pipe := s.client.Pipeline()
	for _, mapping := range mappings {
		pipe.Set(ctx, "wa:lids:lid:"+encode(mapping.LID.User), mapping.PN.User, 0)
		pipe.Set(ctx, "wa:lids:pn:"+encode(mapping.PN.User), mapping.LID.User, 0)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error) {
	user, err := s.client.Get(ctx, "wa:lids:lid:"+encode(lid.User)).Result()
	if errors.Is(err, goredis.Nil) {
		return types.EmptyJID, nil
	}
	if err != nil {
		return types.EmptyJID, err
	}
	return types.NewJID(user, types.DefaultUserServer), nil
}

func (s *Store) GetLIDForPN(ctx context.Context, pn types.JID) (types.JID, error) {
	user, err := s.client.Get(ctx, "wa:lids:pn:"+encode(pn.User)).Result()
	if errors.Is(err, goredis.Nil) {
		return types.EmptyJID, nil
	}
	if err != nil {
		return types.EmptyJID, err
	}
	return types.NewJID(user, types.HiddenUserServer), nil
}

func (s *Store) GetManyLIDsForPNs(ctx context.Context, pns []types.JID) (map[types.JID]types.JID, error) {
	result := make(map[types.JID]types.JID, len(pns))
	if len(pns) == 0 {
		return result, nil
	}
	keys := make([]string, len(pns))
	for i, pn := range pns {
		keys[i] = "wa:lids:pn:" + encode(pn.User)
	}
	values, err := s.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, value := range values {
		if user, ok := value.(string); ok {
			result[pns[i]] = types.NewJID(user, types.HiddenUserServer)
		}
	}
	return result, nil
}

func (s *Store) deleteMatching(ctx context.Context, pattern, match string) error {
	if match == "" {
		return nil
	}
	iter := s.client.Scan(ctx, 0, pattern, 500).Iterator()
	var keysToDelete []string
	for iter.Next(ctx) {
		key := iter.Val()
		decoded, err := base64.RawURLEncoding.DecodeString(key[strings.LastIndexByte(key, ':')+1:])
		if err != nil {
			return fmt.Errorf("decode Redis key %q: %w", key, err)
		}
		if contains(string(decoded), match) {
			keysToDelete = append(keysToDelete, key)
		}
	}
	if err := iter.Err(); err != nil {
		return err
	}
	if len(keysToDelete) > 0 {
		return s.client.Del(ctx, keysToDelete...).Err()
	}
	return nil
}

func encode(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

func encodeBytes(value []byte) string {
	return base64.RawURLEncoding.EncodeToString(value)
}

func contains(value, substring string) bool {
	return strings.Contains(value, substring)
}

var _ store.DeviceContainer = (*Store)(nil)
var _ store.AllSessionSpecificStores = (*Store)(nil)
var _ store.AllGlobalStores = (*Store)(nil)
