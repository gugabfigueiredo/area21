// Package waitingshop is a shop that accepts a payment and takes the money later, as an escrow does.
package waitingshop

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// LNDEnv names the REST address of the shop's LND node.
	LNDEnv = "A21_SHOP_LND_URL"
	// HoldEnv names how long the shop waits before it takes the money, such as 20s.
	HoldEnv = "A21_SHOP_HOLD"
	// SecretsEnv names the folder with the files CertFile, MacaroonFile and KeyFile.
	SecretsEnv = "A21_SHOP_SECRETS"

	CertFile     = "lnd.cert"
	MacaroonFile = "lnd.macaroon.hex"
	KeyFile      = "key"

	lookEvery = 500 * time.Millisecond
	shortKey  = 16
)

// Shop hands out invoices that LND holds, and takes the money of each a while after it arrived.
type Shop struct {
	lnd  *lnd
	key  []byte
	hold time.Duration
	log  *slog.Logger
	now  func() time.Time
	held map[string]bool
	said string
}

// Invoice is one bill of the shop.
type Invoice struct {
	Bolt11 string `json:"bolt11"`
	Hash   string `json:"payment_hash"`
}

// New reads the settings of a shop from the environment.
func New(getenv func(string) string, log io.Writer) (*Shop, error) {
	secrets := getenv(SecretsEnv)
	for name, value := range map[string]string{LNDEnv: getenv(LNDEnv), HoldEnv: getenv(HoldEnv), SecretsEnv: secrets} {
		if value == "" {
			return nil, fmt.Errorf("%s is required", name)
		}
	}
	hold, err := time.ParseDuration(getenv(HoldEnv))
	if err != nil || hold <= 0 {
		return nil, fmt.Errorf("%s %q is not a time such as 20s", HoldEnv, getenv(HoldEnv))
	}
	files := map[string]string{}
	for _, name := range []string{CertFile, MacaroonFile, KeyFile} {
		raw, err := os.ReadFile(filepath.Join(secrets, name))
		if err != nil {
			return nil, fmt.Errorf("read secret: %w", err)
		}
		files[name] = strings.TrimSpace(string(raw))
	}
	if len(files[KeyFile]) < shortKey {
		return nil, fmt.Errorf("secret %s is too short", KeyFile)
	}
	node, err := newLND(getenv(LNDEnv), []byte(files[CertFile]), files[MacaroonFile])
	if err != nil {
		return nil, err
	}
	return &Shop{lnd: node, key: []byte(files[KeyFile]), hold: hold, log: slog.New(slog.NewJSONHandler(log, nil)), now: time.Now, held: map[string]bool{}}, nil
}

// preimage is what the shop takes the money with. It follows from the memo, so a restarted shop still knows it.
func (s *Shop) preimage(memo string) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(memo))
	return mac.Sum(nil)
}

// Invoice makes an invoice whose money waits until the shop takes it.
func (s *Shop) Invoice(ctx context.Context, memo string, sat int) (Invoice, error) {
	if memo == "" || sat < 1 {
		return Invoice{}, errors.New("an invoice needs a memo and a price of at least 1 sat")
	}
	hash := sha256.Sum256(s.preimage(memo))
	bolt11, err := s.lnd.addHoldInvoice(ctx, memo, hash[:], sat)
	if err != nil {
		return Invoice{}, err
	}
	return Invoice{Bolt11: bolt11, Hash: hex.EncodeToString(hash[:])}, nil
}

// Run takes the money of each invoice once it has waited long enough, until ctx ends. What fails is tried again.
func (s *Shop) Run(ctx context.Context) {
	s.log.Info("open", "hold", s.hold.String())
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		if err := s.look(ctx); ctx.Err() == nil {
			s.complain(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// complain logs a trouble when it begins, changes or ends, and not every time.
func (s *Shop) complain(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text == s.said {
		return
	}
	s.said = text
	s.log.Info(cmp.Or(text, "lnd answers again"))
}

func (s *Shop) look(ctx context.Context) error {
	accepted, err := s.lnd.accepted(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, one := range accepted {
		preimage := s.preimage(one.memo)
		if hash := sha256.Sum256(preimage); hex.EncodeToString(hash[:]) != one.hash {
			continue
		}
		log := s.log.With("invoice", one.hash, "memo", one.memo)
		if !s.held[one.hash] {
			s.held[one.hash] = true
			log.Info("holds the payment", "since", one.since)
		}
		if s.now().Before(one.since.Add(s.hold)) {
			continue
		}
		if err := s.lnd.settle(ctx, preimage); err != nil {
			failed = append(failed, err)
			continue
		}
		log.Info("took the money")
	}
	return errors.Join(failed...)
}

// WriteInvoice makes an invoice and writes it as JSON, for whoever runs the program in the pod of the shop.
func (s *Shop) WriteInvoice(ctx context.Context, w io.Writer, memo string, sat int) error {
	invoice, err := s.Invoice(ctx, memo, sat)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(invoice)
}
