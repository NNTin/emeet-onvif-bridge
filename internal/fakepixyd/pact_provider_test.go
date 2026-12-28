//go:build pact

// Provider verification: the consumer pact the bridge's pixyd client wrote
// (contracts/pacts/) is replayed against the fake daemon, so that the fake
// keeps the same contract as the real emeet-pixyd. See contracts/README.md.
//
// Run with: go test -tags pact ./internal/fakepixyd/ (needs cgo and
// libpact_ffi). Do not run it in the same go test invocation as the consumer
// tests in internal/pixyd, which rewrite the pact file.
package fakepixyd

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/pact-foundation/pact-go/v2/models"
	"github.com/pact-foundation/pact-go/v2/provider"
)

const pactFile = "../../contracts/pacts/emeet-onvif-bridge-emeet-pixyd.json"

// pactStates returns the provider state names the pact uses.
func pactStates(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(pactFile)
	if err != nil {
		t.Fatal(err)
	}
	var pact struct {
		Interactions []struct {
			ProviderStates []struct {
				Name string `json:"name"`
			} `json:"providerStates"`
		} `json:"interactions"`
	}
	if err := json.Unmarshal(b, &pact); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, in := range pact.Interactions {
		for _, s := range in.ProviderStates {
			if !slices.Contains(names, s.Name) {
				names = append(names, s.Name)
			}
		}
	}
	return names
}

func TestPactProvider(t *testing.T) {
	// The verifier answers an unknown state with 200 and goes on, so check
	// up front that the fake can set up every state the pact uses.
	known := ProviderStates()
	for _, s := range pactStates(t) {
		if !slices.Contains(known, s) {
			t.Errorf("the pact uses provider state %q, which the fake does not set up (see providerStates in fakepixyd.go)", s)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	d := New(nil)
	// The verifier reads the whole response; end the live view after a frame.
	d.SetStreamFrameLimit(1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	handlers := models.StateHandlers{}
	for _, name := range known {
		handlers[name] = func(setup bool, _ models.ProviderState) (models.ProviderStateResponse, error) {
			if !setup {
				return nil, nil
			}
			return nil, d.SetProviderState(name)
		}
	}

	err = provider.NewVerifier().VerifyProvider(t, provider.VerifyRequest{
		Provider:        "emeet-pixyd",
		ProviderBaseURL: "http://" + ln.Addr().String(),
		PactFiles:       []string{pactFile},
		StateHandlers:   handlers,
	})
	if err != nil {
		t.Fatal(err)
	}
}
