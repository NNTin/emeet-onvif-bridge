// Command emeet-onvif-bridge exposes an ONVIF-compatible API for an EMEET
// PIXY camera driven by emeet-pixyd.
//
// Usage:
//
//	emeet-onvif-bridge [run] [flags]   serve (default)
//	emeet-onvif-bridge check [flags]   check emeet-pixyd compatibility and exit
//	emeet-onvif-bridge version         print the version
//	emeet-onvif-bridge jwk [-kid KID] KEY-FILE
//	                                   print the public JWK of a P-256 key
//	                                   (-frigate-auth client-assertion)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NNTin/emeet-onvif-bridge/internal/config"
	"github.com/NNTin/emeet-onvif-bridge/internal/frigate"
	"github.com/NNTin/emeet-onvif-bridge/internal/onvif"
	"github.com/NNTin/emeet-onvif-bridge/internal/onvif/wsse"
	"github.com/NNTin/emeet-onvif-bridge/internal/pixyd"
	"github.com/NNTin/emeet-onvif-bridge/internal/privacy"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := "run"
	if len(args) > 0 && (args[0] == "run" || args[0] == "check" || args[0] == "version") {
		cmd, args = args[0], args[1:]
	}
	if cmd == "version" {
		fmt.Fprintln(stdout, version)
		return 0
	}
	if len(args) > 0 && args[0] == "jwk" {
		return printJWK(args[1:], stdout, stderr)
	}
	cfg, err := config.Parse("emeet-onvif-bridge "+cmd, args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	client, err := pixyd.New(cfg.PixydURL, nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cmd == "check" {
		rep, err := checkPixyd(ctx, client)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintln(stdout, rep)
		if !rep.OK() {
			return 1
		}
		return 0
	}
	if err := serve(ctx, cfg, getenv, client, log); err != nil {
		log.Error("bridge stopped", "error", err)
		return 1
	}
	return 0
}

func checkPixyd(ctx context.Context, client *pixyd.Client) (pixyd.CompatibilityReport, error) {
	ctx, cancel := context.WithTimeout(ctx, pixyd.DefaultTimeout)
	defer cancel()
	return client.Compatibility(ctx)
}

func serve(ctx context.Context, cfg config.Config, getenv func(string) string, client *pixyd.Client, log *slog.Logger) error {
	password, err := cfg.Password(getenv)
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()
	onvifSrv, err := onvif.New(onvif.Options{
		Credentials:    wsse.Credentials{Username: cfg.Username, Password: password},
		AdvertiseHost:  cfg.AdvertiseHost,
		AdvertisePort:  cfg.AdvertisePort,
		RTSPHost:       cfg.RTSPHost,
		RTSPPort:       cfg.RTSPPort,
		RTSPPath:       cfg.RTSPPath,
		SnapshotPath:   onvif.SnapshotPath,
		SnapshotSource: cfg.SnapshotSource,
		Video:          onvif.Video{Width: cfg.VideoWidth, Height: cfg.VideoHeight, FrameRate: cfg.VideoFrameRate},
		Pixyd:          client,
		PTZ:            onvif.PTZOptions{PanSpeed: cfg.PanSpeed, TiltSpeed: cfg.TiltSpeed, ZoomSpeed: cfg.ZoomSpeed},
		GesturePresets: onvif.GesturePresets{Enabled: cfg.GesturePresets, On: cfg.GestureOnPreset, Off: cfg.GestureOffPreset},
		Hostname:       hostname,
		BridgeVersion:  version,
		Log:            log,
	})
	if err != nil {
		return err
	}
	log.Info("starting", "version", version, "listen", cfg.Listen, "pixyd", client.BaseURL(), "user", cfg.Username)
	if rep, err := checkPixyd(ctx, client); err != nil {
		// pixyd may start later than the bridge; keep running.
		log.Warn("emeet-pixyd compatibility check failed", "error", err)
	} else if !rep.OK() {
		log.Warn("emeet-pixyd is not fully compatible", "report", rep.String())
	} else {
		log.Info("emeet-pixyd compatible", "report", rep.String())
	}
	if cfg.GesturePresets {
		log.Info("gesture presets switch hand-gesture control", "on", cfg.GestureOnPreset, "off", cfg.GestureOffPreset)
		// A pixyd preset of the same name is hidden from ONVIF clients.
		if presets, _, err := client.Presets(ctx); err == nil {
			for _, p := range presets {
				if p.Name == cfg.GestureOnPreset || p.Name == cfg.GestureOffPreset {
					log.Warn("emeet-pixyd has a preset named like a gesture preset; ONVIF clients see the gesture preset instead (rename one of them)", "preset", p.Name)
				}
			}
		}
	}

	if cfg.FrigateURL != "" {
		fc, err := frigate.New(cfg.FrigateURL, cfg.FrigateCamera, cfg.FrigateAuth(), nil)
		if err != nil {
			return err
		}
		f := privacy.New(fc, client, privacy.Options{
			Interval: cfg.FrigatePoll, Grace: cfg.FrigateGrace, OnDelay: cfg.FrigateOnDelay, Log: log,
		})
		// Who the bridge is to Frigate; no secrets.
		who := []any{"auth", cfg.FrigateAuthMode}
		switch cfg.FrigateAuthMode {
		case frigate.AuthClientAssertion:
			who = append(who, "client_id", cfg.FrigateClientID)
		case frigate.AuthClientCredentials:
			who = append(who, "client_id", cfg.FrigateClientID, "user", cfg.FrigateUser)
		case frigate.AuthFrigateLogin, frigate.AuthBasic:
			who = append(who, "user", cfg.FrigateUser)
		}
		log.Info("privacy follows Frigate's camera switch",
			append([]any{"frigate", cfg.FrigateURL, "camera", cfg.FrigateCamera}, who...)...)
		go f.Run(ctx)
	}

	mux := http.NewServeMux()
	mux.Handle("/onvif/", onvifSrv.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintln(w, "ok")
	})
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		// SOAP requests are small (at most 1 MiB is read); slow clients
		// must not hold connections open.
		ReadTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// printJWK prints the public half of the client-assertion key as a JWK,
// with its kid, for the identity provider to trust. It prints no private
// material.
func printJWK(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("emeet-onvif-bridge jwk", flag.ContinueOnError)
	fs.SetOutput(stderr)
	kid := fs.String("kid", "", "kid to put into the JWK (default: the RFC 7638 thumbprint, as -frigate-key-id defaults to)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: emeet-onvif-bridge jwk [-kid KID] KEY-FILE")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	key, err := frigate.LoadKey(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	jwk, err := frigate.PublicJWK(key, *kid)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	out, _ := json.Marshal(jwk)
	fmt.Fprintln(stdout, string(out))
	return 0
}
