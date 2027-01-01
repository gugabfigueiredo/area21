package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/gugabfigueiredo/area21/internal/waitingshop"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "a21-waiting-shop: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	shop, err := waitingshop.New(os.Getenv, os.Stdout)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		shop.Run(ctx)
		return nil
	}
	if len(args) != 3 || args[0] != "invoice" {
		return errors.New("usage: a21-waiting-shop [invoice <memo> <sat>]")
	}
	sat, err := strconv.Atoi(args[2])
	if err != nil {
		return fmt.Errorf("price %q is not a number", args[2])
	}
	return shop.WriteInvoice(ctx, os.Stdout, args[1], sat)
}
