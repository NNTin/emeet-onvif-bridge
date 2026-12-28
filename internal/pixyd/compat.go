package pixyd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Operation is one emeet-pixyd HTTP operation the bridge depends on.
type Operation struct {
	Method string // upper case
	Path   string // OpenAPI path template
}

func (o Operation) String() string { return o.Method + " " + o.Path }

// RequiredOperations are the emeet-pixyd operations the deployment depends
// on: the ones the bridge calls (including privacy on and off, which follow
// Frigate's camera switch, and gesture control on and off, which the
// optional gesture presets switch and read back with sync), and GET /api/stream, which go2rtc reads the
// live view from (see OpenStream). The consumer contract tests cover each of
// them, and Compatibility checks a running daemon's /openapi.json for them.
var RequiredOperations = []Operation{
	{http.MethodGet, "/api/status"},
	{http.MethodGet, "/api/health"},
	{http.MethodGet, "/api/ptz"},
	{http.MethodPost, "/api/ptz/pan"},
	{http.MethodPost, "/api/ptz/tilt"},
	{http.MethodPost, "/api/ptz/zoom"},
	{http.MethodPost, "/api/center"},
	{http.MethodGet, "/api/preset"},
	{http.MethodPost, "/api/preset/save/{name}"},
	{http.MethodPost, "/api/preset/load/{name}"},
	{http.MethodPost, "/api/preset/delete/{name}"},
	{http.MethodGet, "/api/stream"},
	{http.MethodPost, "/api/privacy"},
	{http.MethodPost, "/api/idle"},
	{http.MethodPost, "/api/gesture-on"},
	{http.MethodPost, "/api/gesture-off"},
	{http.MethodPost, "/api/sync"},
}

// CompatibilityReport is the result of checking a daemon's API description.
type CompatibilityReport struct {
	// SpecAvailable is false when the daemon serves no /openapi.json
	// (emeet-pixyd v0.7.0 and earlier have no JSON action API).
	SpecAvailable bool
	// Version is info.version of the daemon's spec ("dev" or a git SHA for
	// unreleased builds).
	Version string
	// Missing lists required operations the daemon does not describe.
	Missing []Operation
}

// OK reports whether the daemon describes every required operation.
func (r CompatibilityReport) OK() bool { return r.SpecAvailable && len(r.Missing) == 0 }

func (r CompatibilityReport) String() string {
	switch {
	case !r.SpecAvailable:
		return "emeet-pixyd serves no /openapi.json; a build newer than v0.7.0 is required"
	case len(r.Missing) == 0:
		return fmt.Sprintf("emeet-pixyd %s provides all %d required operations", r.Version, len(RequiredOperations))
	default:
		names := make([]string, len(r.Missing))
		for i, m := range r.Missing {
			names[i] = m.String()
		}
		return fmt.Sprintf("emeet-pixyd %s lacks required operations: %s", r.Version, strings.Join(names, ", "))
	}
}

// maxSpecBytes bounds the size of a daemon's API description.
const maxSpecBytes = 4 << 20

// Compatibility fetches the daemon's /openapi.json and checks it describes
// every operation in RequiredOperations. Transport failures are returned as
// errors; a daemon without a spec gives a report with SpecAvailable false.
func (c *Client) Compatibility(ctx context.Context) (CompatibilityReport, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+"/openapi.json", nil)
	if err != nil {
		return CompatibilityReport{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return CompatibilityReport{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return CompatibilityReport{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return CompatibilityReport{}, fmt.Errorf("GET /openapi.json: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSpecBytes))
	if err != nil {
		return CompatibilityReport{}, err
	}
	return CheckSpec(body)
}

// CheckSpec checks an OpenAPI document for RequiredOperations.
func CheckSpec(spec []byte) (CompatibilityReport, error) {
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		return CompatibilityReport{}, fmt.Errorf("parse /openapi.json: %w", err)
	}
	rep := CompatibilityReport{SpecAvailable: true, Version: doc.Info.Version}
	for _, op := range RequiredOperations {
		item, ok := doc.Paths[op.Path]
		if !ok {
			rep.Missing = append(rep.Missing, op)
			continue
		}
		if _, ok := item[strings.ToLower(op.Method)]; !ok {
			rep.Missing = append(rep.Missing, op)
		}
	}
	sort.Slice(rep.Missing, func(i, j int) bool { return rep.Missing[i].String() < rep.Missing[j].String() })
	return rep, nil
}
