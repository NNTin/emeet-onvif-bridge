// Package config holds the bridge's settings. Each setting is a command-line
// flag with an environment-variable default (EMEET_ONVIF_BRIDGE_<NAME>).
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
)

// EnvPrefix prefixes every environment variable the bridge reads.
const EnvPrefix = "EMEET_ONVIF_BRIDGE_"

// Defaults.
const (
	DefaultPixydURL = "http://127.0.0.1:8090"
	DefaultListen   = ":8000"
)

// Config is the bridge configuration.
type Config struct {
	// PixydURL is the emeet-pixyd base URL. On another machine than the
	// daemon, point it at an SSH local forward.
	PixydURL string
	// Listen is the address the ONVIF HTTP server binds, host:port.
	Listen string
	// LogLevel is debug, info, warn or error.
	LogLevel slog.Level
}

// Parse reads the configuration from args (without the program name) and
// the environment, looked up with getenv. Flags win over the environment.
func Parse(name string, args []string, getenv func(string) string, output io.Writer) (Config, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	env := func(key, def string) string {
		if v := getenv(EnvPrefix + key); v != "" {
			return v
		}
		return def
	}
	var c Config
	var level string
	fs.StringVar(&c.PixydURL, "pixyd-url", env("PIXYD_URL", DefaultPixydURL), "emeet-pixyd base URL (env "+EnvPrefix+"PIXYD_URL)")
	fs.StringVar(&c.Listen, "listen", env("LISTEN", DefaultListen), "ONVIF listen address host:port (env "+EnvPrefix+"LISTEN)")
	fs.StringVar(&level, "log-level", env("LOG_LEVEL", "info"), "log level: debug, info, warn or error (env "+EnvPrefix+"LOG_LEVEL)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	if err := c.LogLevel.UnmarshalText([]byte(level)); err != nil {
		return Config{}, fmt.Errorf("-log-level: %w", err)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return Config{}, fmt.Errorf("-listen %q: %w", c.Listen, err)
	}
	if c.PixydURL == "" {
		return Config{}, errors.New("-pixyd-url is empty")
	}
	return c, nil
}
