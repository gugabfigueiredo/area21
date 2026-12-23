package nostrwire

import (
	"crypto/sha256"
	"fmt"
	"strconv"

	"fiatjaf.com/nostr"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// Sign sets the event's public key, id and signature.
func Sign(ev *nostr.Event, key nostr.SecretKey) error {
	private, _ := btcec.PrivKeyFromBytes(key[:])
	ev.PubKey = key.Public()
	if ev.Tags == nil {
		ev.Tags = nostr.Tags{}
	}
	ev.ID = EventID(*ev)
	sig, err := schnorr.Sign(private, ev.ID[:])
	if err != nil {
		return fmt.Errorf("sign event: %w", err)
	}
	copy(ev.Sig[:], sig.Serialize())
	return nil
}

// Verify reports whether both the id and the signature belong to the event.
func Verify(ev nostr.Event) bool {
	if EventID(ev) != ev.ID {
		return false
	}
	pubKey, err := schnorr.ParsePubKey(ev.PubKey[:])
	if err != nil {
		return false
	}
	sig, err := schnorr.ParseSignature(ev.Sig[:])
	return err == nil && sig.Verify(ev.ID[:], pubKey)
}

// EventID computes the id of an event.
//
// WHY: the library hashes control characters unescaped, so relays refuse its ids; NIP-01 asks for \b and \f https://github.com/nostr-protocol/nips/blob/master/01.md
func EventID(ev nostr.Event) nostr.ID {
	b := fmt.Appendf(nil, `[0,"%s",%d,%d,[`, ev.PubKey.Hex(), int64(ev.CreatedAt), uint16(ev.Kind))
	for i, tag := range ev.Tags {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '[')
		for j, value := range tag {
			if j > 0 {
				b = append(b, ',')
			}
			b = appendText(b, value)
		}
		b = append(b, ']')
	}
	b = append(b, "],"...)
	b = appendText(b, ev.Content)
	return sha256.Sum256(append(b, ']'))
}

func appendText(b []byte, text string) []byte {
	b = append(b, '"')
	for i := range len(text) {
		switch c := text[i]; {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c >= ' ':
			b = append(b, c)
		case c == '\b' || c == '\t' || c == '\n' || c == '\f' || c == '\r':
			quoted := strconv.Quote(string(rune(c)))
			b = append(b, quoted[1:len(quoted)-1]...)
		default:
			b = fmt.Appendf(b, `\u%04x`, c)
		}
	}
	return append(b, '"')
}
