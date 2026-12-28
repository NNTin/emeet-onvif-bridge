//go:build pact

// Package realpixyd verifies the consumer pact (contracts/pacts/) against a
// real emeet-pixyd build that runs without a camera. Such a daemon only
// reaches the provider state "the camera is offline", so only the
// interactions with that state are verified here; the others need a
// connected camera and are skipped by name (see skippedStates). fake-pixyd
// verifies all of them (internal/fakepixyd). See contracts/README.md.
//
// Run with scripts/verify-real-pixyd.sh, or:
//
//	EMEET_PIXYD_BIN=/path/to/emeet-pixyd go test -tags pact ./internal/realpixyd/
//
// (needs cgo and libpact_ffi). The test starts the binary on loopback with a
// temporary state directory and no update check, and refuses to run when the
// daemon reports a connected camera: never run it on a camera host.
package realpixyd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pact-foundation/pact-go/v2/models"
	"github.com/pact-foundation/pact-go/v2/provider"
)

const pactFile = "../../contracts/pacts/emeet-onvif-bridge-emeet-pixyd.json"

const stateOffline = "the camera is offline"

// verifiedStates are the provider states a real emeet-pixyd build reaches
// without a camera. Each check confirms that the running daemon is in the
// state; nothing is faked in the daemon.
var verifiedStates = map[string]func(context.Context, string) error{
	stateOffline: checkOffline,
}

// skippedStates are the provider states a daemon without a camera cannot
// reach, with the reason. Their interactions are verified against fake-pixyd
// only.
var skippedStates = map[string]string{
	"the camera is online and idle":                        "needs a connected camera: without one, pixyd answers device.not_found (503) for position reads, moves and center",
	"the camera is online and a preset named door exists":  "needs a connected camera: saving a preset reads the camera position, so no preset can be created without one",
	"the camera is online and no preset named xyz exists":  "needs a connected camera: the precondition says online, and pixyd without a camera is offline",
	"the camera is online and in privacy mode":             "needs a connected camera: without one, pixyd answers the stream with stream.no_device before it checks privacy",
	"the camera is online and another client is streaming": "needs a connected camera: without one, no stream starts that could hold the only stream slot",
}

type interaction struct {
	Description    string `json:"description"`
	ProviderStates []struct {
		Name string `json:"name"`
	} `json:"providerStates"`
}

func readPact(t *testing.T) []interaction {
	t.Helper()
	b, err := os.ReadFile(pactFile)
	if err != nil {
		t.Fatal(err)
	}
	var pact struct {
		Interactions []interaction `json:"interactions"`
	}
	if err := json.Unmarshal(b, &pact); err != nil {
		t.Fatal(err)
	}
	return pact.Interactions
}

// state returns the interaction's single provider state; the bridge's
// consumer tests give every interaction exactly one.
func (in interaction) state(t *testing.T) string {
	t.Helper()
	if len(in.ProviderStates) != 1 {
		t.Fatalf("interaction %q has %d provider states, want 1", in.Description, len(in.ProviderStates))
	}
	return in.ProviderStates[0].Name
}

func TestPactRealPixyd(t *testing.T) {
	bin := os.Getenv("EMEET_PIXYD_BIN")
	if bin == "" {
		t.Skip("EMEET_PIXYD_BIN is not set; see scripts/verify-real-pixyd.sh")
	}

	// Every state of the pact is either verified or skipped by name.
	interactions := readPact(t)
	want := map[string]int{} // verified state -> number of interactions
	for _, in := range interactions {
		s := in.state(t)
		_, verified := verifiedStates[s]
		_, skipped := skippedStates[s]
		switch {
		case verified:
			want[s]++
		case !skipped:
			t.Errorf("the pact uses provider state %q, which is neither in verifiedStates nor in skippedStates", s)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	base := startDaemon(t, bin)
	ctx := context.Background()
	if err := checkOffline(ctx, base); err != nil {
		t.Fatalf("refusing to verify: %v", err)
	}

	states := make([]string, 0, len(want))
	for s := range want {
		states = append(states, s)
	}
	slices.Sort(states)
	for _, s := range states {
		t.Run(s, func(t *testing.T) {
			var setups atomic.Int32
			check := verifiedStates[s]
			err := provider.NewVerifier().VerifyProvider(t, provider.VerifyRequest{
				Provider:        "emeet-pixyd",
				ProviderBaseURL: base,
				PactFiles:       []string{pactFile},
				FilterState:     "^" + regexp.QuoteMeta(s) + "$",
				StateHandlers: models.StateHandlers{
					s: func(setup bool, _ models.ProviderState) (models.ProviderStateResponse, error) {
						if !setup {
							return nil, nil
						}
						setups.Add(1)
						return nil, check(ctx, base)
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Guards against a filter that selected nothing.
			if got := int(setups.Load()); got != want[s] {
				t.Fatalf("verified %d interactions with state %q, the pact has %d", got, s, want[s])
			}
		})
	}

	// List what was not verified against the real build.
	for _, in := range interactions {
		s := in.state(t)
		if reason, ok := skippedStates[s]; ok {
			t.Run("skipped/"+in.Description, func(t *testing.T) {
				t.Skipf("state %q %s; verified against fake-pixyd only", s, reason)
			})
		}
	}
}

// checkOffline confirms that the daemon reports no connected camera.
func checkOffline(ctx context.Context, base string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/status", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var st struct {
		Online       bool `json:"online"`
		Controllable bool `json:"controllable"`
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /api/status: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return fmt.Errorf("GET /api/status: %w", err)
	}
	if st.Online || st.Controllable {
		return fmt.Errorf("emeet-pixyd reports a connected camera (online %v, controllable %v); this test only runs without one", st.Online, st.Controllable)
	}
	return nil
}

// startDaemon runs the emeet-pixyd binary on a free loopback port, with its
// state and runtime directories in a temporary directory and the update
// check off, and returns its base URL once it serves /openapi.json.
func startDaemon(t *testing.T, bin string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	dir := t.TempDir()
	var log bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		"EMEET_PIXYD_WEB_ADDR="+addr,
		"EMEET_PIXYD_STATE_DIR="+filepath.Join(dir, "state"),
		"XDG_RUNTIME_DIR="+dir,
		"EMEET_PIXYD_UPDATE_CHECK=off",
	)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Logf("emeet-pixyd log:\n%s", log.String())
		}
	})

	base := "http://" + addr
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatalf("emeet-pixyd exited during startup")
		default:
		}
		if resp, err := client.Get(base + "/openapi.json"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return base
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("emeet-pixyd did not serve /openapi.json within 30 seconds")
	return ""
}
