// Package nwc holds what an app needs to talk to a wallet over Nostr Wallet Connect (NIP-47), without the relay connection.
package nwc

import (
	"crypto/aes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip04"
	"fiatjaf.com/nostr/nip44"
	"github.com/gugabfigueiredo/area21/internal/nostrwire"
)

const (
	scheme    = "nostr+walletconnect"
	modeNIP04 = "nip04"
	modeNIP44 = "nip44_v2"
)

// Connection is what a wallet gives an app. Encryption is empty until the wallet's info event was read.
type Connection struct {
	Wallet     nostr.PubKey
	Secret     nostr.SecretKey
	Client     nostr.PubKey
	Relays     []string
	Encryption string
}

// Reply is the decrypted answer of a wallet.
type Reply struct {
	ResultType string          `json:"result_type"`
	Error      *Error          `json:"error"`
	Result     json.RawMessage `json:"result"`
}

// Error is why a wallet refused a request.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Parse reads a connection URI.
//
// WHY: the URI format is in NIP-47 https://github.com/nostr-protocol/nips/blob/master/47.md
func Parse(connection string) (Connection, error) {
	u, err := url.Parse(connection)
	if err != nil {
		return Connection{}, errors.New("not a valid URI")
	}
	if u.Scheme != scheme {
		return Connection{}, fmt.Errorf("scheme is %q, want %s", u.Scheme, scheme)
	}
	wallet, err := nostr.PubKeyFromHex(u.Host)
	if err != nil || wallet.Hex() != u.Host {
		return Connection{}, fmt.Errorf("wallet key %q is not valid", u.Host)
	}
	// WHY: the library pads a short secret with zeros, and NIP-47 asks for 32 bytes https://github.com/nostr-protocol/nips/blob/master/47.md
	secret, err := nostr.SecretKeyFromHex(u.Query().Get("secret"))
	if err != nil || secret.Hex() != u.Query().Get("secret") {
		return Connection{}, errors.New("secret is not a 32-byte hex key")
	}
	return Connection{Wallet: wallet, Secret: secret, Client: secret.Public(), Relays: u.Query()["relay"]}, nil
}

// CheckInfo reports why an event is not the info event of the wallet, or nil.
func CheckInfo(info nostr.Event, wallet nostr.PubKey) error {
	if info.Kind != nostr.KindNWCWalletInfo {
		return fmt.Errorf("wallet info has kind %d, want %d", info.Kind, nostr.KindNWCWalletInfo)
	}
	if info.PubKey != wallet {
		return fmt.Errorf("wallet info is signed by %q, not by the wallet", info.PubKey.Hex())
	}
	if !nostrwire.Verify(info) {
		return errors.New("wallet info signature is not valid")
	}
	return nil
}

// ChooseEncryption picks the best encryption an info event announces.
func ChooseEncryption(info nostr.Event) (string, error) {
	methods := strings.Fields(info.Content)
	if !slices.Contains(methods, "pay_invoice") && !slices.Contains(methods, "get_info") {
		return "", fmt.Errorf("wallet info announces no usable method: %q", info.Content)
	}
	// WHY: a wallet that announces no encryption speaks NIP-04 https://github.com/nostr-protocol/nips/blob/master/47.md
	tag := info.Tags.Find("encryption")
	if tag == nil {
		return modeNIP04, nil
	}
	modes := strings.Fields(tag[1])
	for _, mode := range []string{modeNIP44, modeNIP04} {
		if slices.Contains(modes, mode) {
			return mode, nil
		}
	}
	return "", fmt.Errorf("wallet announces no known encryption: %q", tag[1])
}

// Request makes the signed event that asks the wallet for method.
func (c Connection) Request(method string, params any) (nostr.Event, error) {
	payload, err := json.Marshal(map[string]any{"method": method, "params": params})
	if err != nil {
		return nostr.Event{}, err
	}
	content, err := c.Encrypt(string(payload))
	if err != nil {
		return nostr.Event{}, fmt.Errorf("encrypt request: %w", err)
	}
	request := nostr.Event{
		Kind:      nostr.KindNWCWalletRequest,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", c.Wallet.Hex()}, {"encryption", c.Encryption}},
		Content:   content,
	}
	if err := nostrwire.Sign(&request, c.Secret); err != nil {
		return nostr.Event{}, fmt.Errorf("sign request: %w", err)
	}
	return request, nil
}

// Open checks that answer is the wallet's answer to one request, and decrypts it.
func (c Connection) Open(answer nostr.Event, requestID nostr.ID, method string) (Reply, error) {
	if answer.Kind != nostr.KindNWCWalletResponse {
		return Reply{}, fmt.Errorf("answer has kind %d, want %d", answer.Kind, nostr.KindNWCWalletResponse)
	}
	if answer.PubKey != c.Wallet {
		return Reply{}, fmt.Errorf("answer is signed by %q, not by the wallet", answer.PubKey.Hex())
	}
	if !nostrwire.Verify(answer) {
		return Reply{}, errors.New("answer signature is not valid")
	}
	if tag := answer.Tags.Find("p"); tag == nil || tag[1] != c.Client.Hex() {
		return Reply{}, fmt.Errorf("answer p tag is %q, want the client key", tag)
	}
	if tag := answer.Tags.Find("e"); tag == nil || tag[1] != requestID.Hex() {
		return Reply{}, fmt.Errorf("answer e tag is %q, want the request id", tag)
	}
	plain, err := c.Decrypt(answer.Content)
	if err != nil {
		return Reply{}, fmt.Errorf("decrypt answer: %w", err)
	}
	var reply Reply
	if err := json.Unmarshal([]byte(plain), &reply); err != nil {
		return Reply{}, fmt.Errorf("decode answer: %w", err)
	}
	if reply.ResultType != method {
		return Reply{}, fmt.Errorf("answer is for %q, want %q", reply.ResultType, method)
	}
	return reply, nil
}

// Encrypt hides text from everybody but the wallet and this app.
func (c Connection) Encrypt(plain string) (string, error) {
	if c.Encryption == modeNIP04 {
		key, err := nip04.ComputeSharedSecret(c.Wallet, c.Secret)
		if err != nil {
			return "", err
		}
		return nip04.Encrypt(plain, key)
	}
	key, err := nip44.GenerateConversationKey(c.Wallet, c.Secret)
	if err != nil {
		return "", err
	}
	return nip44.Encrypt(plain, key)
}

// Decrypt reads what the wallet encrypted for this app.
func (c Connection) Decrypt(content string) (string, error) {
	if c.Encryption == modeNIP04 {
		key, err := nip04.ComputeSharedSecret(c.Wallet, c.Secret)
		if err != nil {
			return "", err
		}
		// WHY: the library panics on text that is not made of whole AES blocks https://pkg.go.dev/crypto/cipher#NewCBCDecrypter
		if !nip04WholeBlocks(content) {
			return "", errors.New("nip04 text is not made of whole blocks")
		}
		return nip04.Decrypt(content, key)
	}
	key, err := nip44.GenerateConversationKey(c.Wallet, c.Secret)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(content, key)
}

// Read opens a request or an answer of this connection, whichever encryption it uses.
//
// WHY: only NIP-04 text has its start value after "?iv=" https://github.com/nostr-protocol/nips/blob/master/04.md
func (c Connection) Read(content string) (string, error) {
	c.Encryption = modeNIP44
	if strings.Contains(content, "?iv=") {
		c.Encryption = modeNIP04
	}
	return c.Decrypt(content)
}

func nip04WholeBlocks(content string) bool {
	text, start, _ := strings.Cut(content, "?iv=")
	rawText, textErr := base64.StdEncoding.DecodeString(text)
	rawStart, startErr := base64.StdEncoding.DecodeString(start)
	return textErr == nil && startErr == nil && len(rawStart) == aes.BlockSize && len(rawText) > 0 && len(rawText)%aes.BlockSize == 0
}
