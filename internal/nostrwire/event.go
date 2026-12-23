// Package nostrwire reads, signs and verifies Nostr events as NIP-01 defines them.
package nostrwire

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"fiatjaf.com/nostr"
)

var eventFields = []string{"id", "pubkey", "created_at", "kind", "tags", "content", "sig"}

// DecodeEvent reads one event and refuses anything NIP-01 does not allow.
// It does not check the id or the signature.
//
// WHY: the library's own decoder silently repairs a malformed kind, id, key or signature https://pkg.go.dev/fiatjaf.com/nostr#Event.UnmarshalJSON
func DecodeEvent(raw []byte) (nostr.Event, error) {
	if !utf8.Valid(raw) {
		return nostr.Event{}, errors.New("event is not UTF-8 text")
	}
	fields, err := splitFields(raw)
	if err != nil {
		return nostr.Event{}, err
	}
	for _, name := range eventFields {
		if _, ok := fields[name]; !ok {
			return nostr.Event{}, fmt.Errorf("event has no %s", name)
		}
	}
	if len(fields) != len(eventFields) {
		return nostr.Event{}, fmt.Errorf("event must have exactly the %d fields of NIP-01", len(eventFields))
	}

	var ev nostr.Event
	for _, field := range []struct {
		name string
		dst  []byte
	}{{"id", ev.ID[:]}, {"pubkey", ev.PubKey[:]}, {"sig", ev.Sig[:]}} {
		if err := decodeHex(fields[field.name], field.dst); err != nil {
			return nostr.Event{}, fmt.Errorf("%s %w", field.name, err)
		}
	}
	if ev.Kind, err = DecodeKind(fields["kind"]); err != nil {
		return nostr.Event{}, err
	}
	if decode(fields["created_at"], &ev.CreatedAt) != nil {
		return nostr.Event{}, errors.New("created_at must be a whole number")
	}
	if decode(fields["content"], &ev.Content) != nil {
		return nostr.Event{}, errors.New("content must be text")
	}
	if ev.Tags, err = decodeTags(fields["tags"]); err != nil {
		return nostr.Event{}, err
	}
	return ev, nil
}

// SentID returns the id field as the sender wrote it, or "" when there is none.
func SentID(raw []byte) string {
	var fields map[string]json.RawMessage
	var id string
	_ = json.Unmarshal(raw, &fields)
	_ = json.Unmarshal(fields["id"], &id)
	return id
}

// DecodeKind reads an event kind and refuses numbers outside 16 bits.
func DecodeKind(raw json.RawMessage) (nostr.Kind, error) {
	var kind uint16
	if decode(raw, &kind) != nil {
		return 0, errors.New("kind must be a number from 0 to 65535")
	}
	return nostr.Kind(kind), nil
}

// DecodeHex32 reads an event id or public key.
func DecodeHex32(raw json.RawMessage) ([32]byte, error) {
	var out [32]byte
	err := decodeHex(raw, out[:])
	return out, err
}

func splitFields(raw []byte) (map[string]json.RawMessage, error) {
	notObject := errors.New("event is not a JSON object")
	in := json.NewDecoder(bytes.NewReader(raw))
	if start, err := in.Token(); !json.Valid(raw) || err != nil || start != json.Delim('{') {
		return nil, notObject
	}
	fields := make(map[string]json.RawMessage, len(eventFields))
	for in.More() {
		name, err := in.Token()
		if err != nil {
			return nil, notObject
		}
		key := fmt.Sprint(name)
		if _, ok := fields[key]; ok {
			return nil, fmt.Errorf("event has more than one %s", key)
		}
		var value json.RawMessage
		if err := in.Decode(&value); err != nil {
			return nil, notObject
		}
		fields[key] = value
	}
	return fields, nil
}

func decodeHex(raw json.RawMessage, dst []byte) error {
	var text string
	if decode(raw, &text) == nil && len(text) == hex.EncodedLen(len(dst)) && text == strings.ToLower(text) {
		if _, err := hex.Decode(dst, []byte(text)); err == nil {
			return nil
		}
	}
	clear(dst)
	return fmt.Errorf("must be %d lowercase hex digits", hex.EncodedLen(len(dst)))
}

func decodeTags(raw json.RawMessage) (nostr.Tags, error) {
	malformed := errors.New("tags must be lists of text")
	var sent []json.RawMessage
	if decode(raw, &sent) != nil {
		return nil, malformed
	}
	tags := make(nostr.Tags, 0, len(sent))
	for _, rawTag := range sent {
		var values []*string
		if decode(rawTag, &values) != nil {
			return nil, malformed
		}
		tag := make(nostr.Tag, 0, len(values))
		for _, value := range values {
			if value == nil {
				return nil, malformed
			}
			tag = append(tag, *value)
		}
		tags = append(tags, tag)
	}
	return tags, nil
}

func decode(raw json.RawMessage, dst any) error {
	if string(raw) == "null" {
		return errors.New("value is null")
	}
	return json.Unmarshal(raw, dst)
}
