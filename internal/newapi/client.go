// Package newapi is the small part of New API's HTTP API that the ledger uses.
package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
)

type Client struct {
	Base  string // for example http://new-api:3000
	Token string // an access token of an administrator, with the scopes profile:read and user:write
	HTTP  *http.Client
}

func New(base, token string) *Client {
	return &Client{Base: strings.TrimRight(base, "/"), Token: token, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

type User struct {
	ID          int    `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        int    `json:"role"`
	Status      int    `json:"status"`
}

// Admin is the lowest New API role that may manage users.
const Admin = 10

type envelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// call sends one request. status is 0 when no answer came.
func (c *Client) call(ctx context.Context, method, path, authorization string, body any) (status int, env envelope, err error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, env, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, reader)
	if err != nil {
		return 0, env, err
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return 0, env, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return res.StatusCode, env, err
	}
	_ = json.Unmarshal(raw, &env) // an answer that is not the usual envelope leaves env empty
	return res.StatusCode, env, nil
}

// Visitor asks New API who holds the dashboard credential in an Authorization header.
// ok is false when New API does not accept the credential.
func (c *Client) Visitor(ctx context.Context, authorization string) (user User, ok bool, err error) {
	status, env, err := c.call(ctx, http.MethodGet, "/api/user/self", authorization, nil)
	if err != nil {
		return user, false, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || (status == http.StatusOK && !env.Success) {
		return user, false, nil
	}
	if status != http.StatusOK {
		return user, false, fmt.Errorf("New API answered %d to /api/user/self", status)
	}
	if err := json.Unmarshal(env.Data, &user); err != nil || user.ID == 0 {
		return user, false, fmt.Errorf("New API's /api/user/self answer has no user")
	}
	return user, user.Status == 1, nil
}

// Self is the New API user the service's own token belongs to.
func (c *Client) Self(ctx context.Context) (User, error) {
	user, ok, err := c.Visitor(ctx, "Bearer "+c.Token)
	if err != nil {
		return user, err
	}
	if !ok {
		return user, fmt.Errorf("New API does not accept the service's access token")
	}
	if user.Role < Admin {
		return user, fmt.Errorf("the service's access token belongs to %q, who is not an administrator", user.Username)
	}
	return user, nil
}

// AdjustWallet implements ledger.Adjuster with New API's own quota adjustment.
func (c *Client) AdjustWallet(ctx context.Context, user int, delta int64) error {
	mode, value := "add", delta
	if delta < 0 {
		mode, value = "subtract", -delta
	}
	status, env, err := c.call(ctx, http.MethodPost, "/api/user/manage", "Bearer "+c.Token,
		map[string]any{"id": user, "action": "add_quota", "mode": mode, "value": value})
	switch {
	case err != nil:
		return err
	case status == http.StatusOK && env.Success:
		return nil
	case status >= 500:
		return fmt.Errorf("New API answered %d", status)
	}
	message := env.Message
	if message == "" {
		message = fmt.Sprintf("HTTP %d", status)
	}
	return &ledger.Rejected{Message: message}
}

type Status struct {
	Version      string  `json:"version"`
	QuotaPerUnit float64 `json:"quota_per_unit"`
	SystemName   string  `json:"system_name"`
}

// Status reads New API's public status: its version and how many quota units make one US dollar.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	status, env, err := c.call(ctx, http.MethodGet, "/api/status", "", nil)
	if err != nil {
		return s, err
	}
	if status != http.StatusOK || !env.Success {
		return s, fmt.Errorf("New API answered %d to /api/status", status)
	}
	if err := json.Unmarshal(env.Data, &s); err != nil {
		return s, err
	}
	if s.QuotaPerUnit <= 0 {
		s.QuotaPerUnit = 500000
	}
	return s, nil
}
