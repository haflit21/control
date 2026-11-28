// Package sentinel asks the homelab's control plane (dépôt ahomelab/sentinel)
// where Jellyfin's video conversions run: on the NAS (no graphics card, no
// video conversion) or on the desktop PC, which Sentinel wakes when it
// sleeps. Control only relays a click; Sentinel holds the state and decides.
//
//	GET  {url}/api/ci/transcode
//	POST {url}/api/ci/transcode   {"mode": "pc" | "nas"}
//
// with the token of the client "control" of Sentinel (SENTINEL_TOKEN).
package sentinel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	URL   string // e.g. https://sentinel.ahomelab.io
	Token string
	HTTP  *http.Client
}

// State of the conversions.
type State struct {
	Mode    string `json:"mode"`    // pc | nas
	Pending bool   `json:"pending"` // the PC is waking before "pc"
	Status  string `json:"status"`  // of the wake job: "proposed" waits for an approval in Sentinel
	Note    string `json:"note"`
}

func (c *Client) call(ctx context.Context, method string, body any) (State, error) {
	var st State
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+"/api/ci/transcode", rd)
	if err != nil {
		return st, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return st, errors.New("Sentinel ne répond pas")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return st, errors.New(e.Error)
		}
		return st, fmt.Errorf("Sentinel a répondu %d", resp.StatusCode)
	}
	if err := json.Unmarshal(b, &st); err != nil || (st.Mode != "pc" && st.Mode != "nas") {
		return st, errors.New("réponse de Sentinel illisible")
	}
	return st, nil
}

// Get reads the state.
func (c *Client) Get(ctx context.Context) (State, error) {
	return c.call(ctx, http.MethodGet, nil)
}

// Set asks for "pc" or "nas".
func (c *Client) Set(ctx context.Context, mode string) (State, error) {
	return c.call(ctx, http.MethodPost, map[string]string{"mode": mode})
}
