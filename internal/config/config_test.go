package config

import (
	"io"
	"log/slog"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaults(t *testing.T) {
	c, err := Parse("t", nil, env(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.PixydURL != DefaultPixydURL || c.Listen != DefaultListen || c.LogLevel != slog.LevelInfo {
		t.Errorf("config = %+v", c)
	}
}

func TestEnvAndFlagPrecedence(t *testing.T) {
	e := env(map[string]string{
		"EMEET_ONVIF_BRIDGE_PIXYD_URL": "http://127.0.0.1:18090",
		"EMEET_ONVIF_BRIDGE_LISTEN":    "127.0.0.1:9000",
		"EMEET_ONVIF_BRIDGE_LOG_LEVEL": "debug",
	})
	c, err := Parse("t", []string{"-listen", "0.0.0.0:8000"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.PixydURL != "http://127.0.0.1:18090" || c.Listen != "0.0.0.0:8000" || c.LogLevel != slog.LevelDebug {
		t.Errorf("config = %+v", c)
	}
}

func TestInvalid(t *testing.T) {
	for _, args := range [][]string{
		{"-listen", "8000"},
		{"-log-level", "loud"},
		{"-pixyd-url", ""},
		{"extra"},
	} {
		if _, err := Parse("t", args, env(nil), io.Discard); err == nil {
			t.Errorf("Parse(%v) accepted", args)
		}
	}
}
