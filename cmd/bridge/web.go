package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/danielgary/shairport-sonos/internal/webui"
)

func executeWeb(args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	state := flags.String("state-dir", "/var/lib/bridge", "persistent web configuration and identities")
	defaultListen := os.Getenv("BRIDGE_UI_LISTEN")
	if defaultListen == "" {
		defaultListen = "127.0.0.1:8080"
	}
	listen := flags.String("listen", defaultListen, "web listener")
	healthURL := flags.String("url", "", "override health URL")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if args[0] == "web-status" {
		target := *healthURL
		if target == "" {
			host, port, err := net.SplitHostPort(*listen)
			if err != nil {
				return err
			}
			if host == "0.0.0.0" || host == "::" || host == "" {
				host = "127.0.0.1"
			}
			target = "http://" + net.JoinHostPort(host, port)
		}
		request, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(target, "/")+"/healthz", nil)
		if err != nil {
			return err
		}
		transport := &http.Transport{Proxy: nil}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			return fmt.Errorf("web health HTTP %d", response.StatusCode)
		}
		_, err = io.Copy(os.Stdout, io.LimitReader(response.Body, 4096))
		return err
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	return webui.Run(ctx, *state, *listen)
}
