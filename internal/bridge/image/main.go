package main

import (
	"fmt"
	"net"
	"os"

	"github.com/gugabfigueiredo/area21/internal/bridge"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "a21-bridge: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	clients, err := net.Listen("tcp", fmt.Sprintf(":%d", bridge.ClientPort))
	if err != nil {
		return err
	}
	tunnels, err := net.Listen("tcp", fmt.Sprintf(":%d", bridge.TunnelPort))
	if err != nil {
		return err
	}
	return bridge.Serve(clients, tunnels)
}
