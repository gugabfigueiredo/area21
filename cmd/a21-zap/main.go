package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"fiatjaf.com/nostr"
)

type config struct {
	Listen      string
	User        string
	LNDURL      string
	LNDCert     []byte
	LNDMacaroon string
	NostrKey    nostr.SecretKey
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "a21-zap:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	lnd, err := newLNDClient(cfg.LNDURL, cfg.LNDCert, cfg.LNDMacaroon)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	s := newZapServer(ctx, cfg, lnd, log)
	srv := &http.Server{Addr: cfg.Listen, Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.InfoContext(ctx, "zap service listening", "addr", cfg.Listen, "user", cfg.User, "nostrPubkey", s.pubKey)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	<-stopped
	s.watchers.Wait()
	return nil
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{Listen: getenv("A21_ZAP_LISTEN"), User: getenv("A21_ZAP_USER"), LNDURL: getenv("A21_ZAP_LND_URL")}
	secrets := getenv("A21_ZAP_SECRETS")
	for name, value := range map[string]string{
		"A21_ZAP_LISTEN": cfg.Listen, "A21_ZAP_USER": cfg.User, "A21_ZAP_LND_URL": cfg.LNDURL, "A21_ZAP_SECRETS": secrets,
	} {
		if value == "" {
			return config{}, fmt.Errorf("%s is required", name)
		}
	}
	read := func(name string) (string, error) {
		raw, err := os.ReadFile(filepath.Join(secrets, name))
		if err != nil {
			return "", fmt.Errorf("read secret: %w", err)
		}
		value := strings.TrimSpace(string(raw))
		if value == "" {
			return "", fmt.Errorf("secret %s is empty", name)
		}
		return value, nil
	}
	cert, certErr := read("lnd.cert")
	macaroon, macaroonErr := read("lnd.macaroon.hex")
	key, keyErr := read("nostr.key")
	if err := errors.Join(certErr, macaroonErr, keyErr); err != nil {
		return config{}, err
	}
	nostrKey, err := nostr.SecretKeyFromHex(key)
	if err != nil || !hex32.MatchString(key) {
		return config{}, errors.New("secret nostr.key is not a 32-byte hex key")
	}
	cfg.LNDCert, cfg.LNDMacaroon, cfg.NostrKey = []byte(cert), macaroon, nostrKey
	return cfg, nil
}
