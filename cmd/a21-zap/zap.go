package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"

	"github.com/nbd-wtf/go-nostr"
)

const maxReceiptRelays = 10

var eventCoordinate = regexp.MustCompile(`^[0-9]+:[0-9a-f]{64}:`)

// WHY: the checks and their order follow NIP-57 Appendix D https://github.com/nostr-protocol/nips/blob/master/57.md
func parseZapRequest(raw string, amountMsat int64, receiptPubKey string) (nostr.Event, error) {
	var ev nostr.Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return nostr.Event{}, errors.New("zap request is not a nostr event")
	}
	if ev.Kind != nostr.KindZapRequest {
		return nostr.Event{}, fmt.Errorf("zap request has kind %d, want %d", ev.Kind, nostr.KindZapRequest)
	}
	if ok, err := ev.CheckSignature(); err != nil || !ok || !ev.CheckID() {
		return nostr.Event{}, errors.New("zap request signature is not valid")
	}
	if n := len(tagValues(ev, "p")); n != 1 {
		return nostr.Event{}, fmt.Errorf("zap request has %d p tags, want 1", n)
	}
	if !nostr.IsValid32ByteHex(tagValue(ev, "p")) {
		return nostr.Event{}, errors.New("zap request p tag is not a public key")
	}
	if events := tagValues(ev, "e"); len(events) > 1 || (len(events) == 1 && !nostr.IsValid32ByteHex(events[0])) {
		return nostr.Event{}, errors.New("zap request must have at most one valid e tag")
	}
	if len(relaysOf(ev)) == 0 {
		return nostr.Event{}, errors.New("zap request names no ws:// or wss:// relay for the receipt")
	}
	if amounts := tagValues(ev, "amount"); len(amounts) > 0 && amounts[0] != strconv.FormatInt(amountMsat, 10) {
		return nostr.Event{}, fmt.Errorf("zap request amount %q differs from the amount parameter %d", amounts[0], amountMsat)
	}
	for _, coordinate := range tagValues(ev, "a") {
		if !eventCoordinate.MatchString(coordinate) {
			return nostr.Event{}, errors.New("zap request a tag is not an event coordinate")
		}
	}
	if senders := tagValues(ev, "P"); len(senders) > 1 || (len(senders) == 1 && senders[0] != receiptPubKey) {
		return nostr.Event{}, errors.New("zap request P tag must be the key that signs the receipt")
	}
	return ev, nil
}

func newZapReceipt(request nostr.Event, rawRequest string, inv invoice, settled invoiceState, key string) (nostr.Event, error) {
	tags := nostr.Tags{{"p", tagValue(request, "p")}, {"P", request.PubKey}}
	for _, name := range []string{"e", "a", "k"} {
		if value := tagValue(request, name); value != "" {
			tags = append(tags, nostr.Tag{name, value})
		}
	}
	tags = append(tags,
		nostr.Tag{"bolt11", inv.Request},
		nostr.Tag{"description", rawRequest},
		nostr.Tag{"preimage", settled.Preimage},
	)
	receipt := nostr.Event{Kind: nostr.KindZap, CreatedAt: nostr.Timestamp(settled.SettledAt), Tags: tags}
	if err := receipt.Sign(key); err != nil {
		return nostr.Event{}, fmt.Errorf("sign zap receipt: %w", err)
	}
	return receipt, nil
}

func relaysOf(ev nostr.Event) []string {
	var relays []string
	for _, tag := range ev.Tags {
		if len(tag) == 0 || tag[0] != "relays" {
			continue
		}
		for _, raw := range tag[1:] {
			if u, err := url.Parse(raw); err == nil && u.Host != "" && (u.Scheme == "ws" || u.Scheme == "wss") && !slices.Contains(relays, raw) {
				relays = append(relays, raw)
			}
		}
	}
	return relays[:min(len(relays), maxReceiptRelays)]
}

func tagValues(ev nostr.Event, name string) []string {
	var values []string
	for _, tag := range ev.Tags {
		if len(tag) == 0 || tag[0] != name {
			continue
		}
		value := ""
		if len(tag) > 1 {
			value = tag[1]
		}
		values = append(values, value)
	}
	return values
}

func tagValue(ev nostr.Event, name string) string {
	if values := tagValues(ev, name); len(values) > 0 {
		return values[0]
	}
	return ""
}
