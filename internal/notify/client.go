// Package notify pushes "Claude needs you" messages to the sapaude-msgs service.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lupguo/agent_monitor/internal/config"
)

// Client posts messages to sapaude-msgs.
type Client struct {
	URL, Token, ChannelID string
	MUID                  int64
	HTTP                  *http.Client
}

// NewClient builds a Client from config; HTTP timeout is c.Timeout.
func NewClient(c config.SapaudeMsgs) *Client {
	return &Client{URL: c.URL, Token: c.Token, ChannelID: c.ChannelID, MUID: c.MUID,
		HTTP: &http.Client{Timeout: c.Timeout}}
}

type recipient struct {
	MUID int64 `json:"muid"`
}

type payload struct {
	Content    string      `json:"content"`
	ChannelID  string      `json:"channel_id"`
	Recipients []recipient `json:"recipients"`
}

// Send posts content and returns the HTTP status and up to 4 KiB of the
// response body. Transport failures and non-2xx responses yield err != nil.
func (c *Client) Send(ctx context.Context, content string) (int, []byte, error) {
	b, err := json.Marshal(payload{Content: content, ChannelID: c.ChannelID, Recipients: []recipient{{MUID: c.MUID}}})
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("sapaude-msgs: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, body, fmt.Errorf("sapaude-msgs: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.StatusCode, body, nil
}
