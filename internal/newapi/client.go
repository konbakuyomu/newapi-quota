// Package newapi is the small part of New API's HTTP API that the ledger uses.
package newapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
)

type Client struct {
	Base  string // for example http://new-api:3000
	Token string // an access token of an administrator, with the scopes profile:read and user:write
	HTTP  *http.Client

	mu      sync.Mutex
	refused string // why New API turned the service's token away the last time; empty once it took it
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

// Self is the New API user the service's own token belongs to. A *ledger.Unauthorized error means
// New API does not accept the token, or it belongs to someone who may not manage users.
func (c *Client) Self(ctx context.Context) (User, error) {
	var user User
	status, env, err := c.asService(ctx, http.MethodGet, "/api/user/self", nil)
	switch {
	case err != nil:
		return user, err
	case status != http.StatusOK: // a busy or broken New API says nothing about the token
		return user, fmt.Errorf("New API answered %d to /api/user/self", status)
	case !env.Success:
		return user, c.turnedAway(refusal(status, env))
	}
	if err := json.Unmarshal(env.Data, &user); err != nil || user.ID == 0 {
		return user, fmt.Errorf("New API's /api/user/self answer has no user")
	}
	switch {
	case user.Status != 1:
		return user, c.turnedAway(fmt.Sprintf("the token belongs to %q, who is disabled", user.Username))
	case user.Role < Admin:
		return user, c.turnedAway(fmt.Sprintf("the token belongs to %q, who is not an administrator", user.Username))
	}
	c.note("")
	return user, nil
}

// AdjustWallet implements ledger.Adjuster with New API's own quota adjustment.
func (c *Client) AdjustWallet(ctx context.Context, user int, delta int64) error {
	mode, value := "add", delta
	if delta < 0 {
		mode, value = "subtract", -delta
	}
	status, env, err := c.asService(ctx, http.MethodPost, "/api/user/manage",
		map[string]any{"id": user, "action": "add_quota", "mode": mode, "value": value})
	switch {
	case err != nil:
		return err
	case status >= 500:
		return fmt.Errorf("New API answered %d", status)
	}
	c.note("") // New API took the token, whatever it says about the change
	if status == http.StatusOK && env.Success {
		return nil
	}
	return &ledger.Rejected{Message: refusal(status, env)}
}

// TokenProblem says why New API turned away the service's own access token the last time the
// service used it, or "" when New API took it.
func (c *Client) TokenProblem() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// asService sends one request with the service's own token. New API answers 401 or 403 from its
// authentication, before any handler looks at the request: that is a *ledger.Unauthorized error.
func (c *Client) asService(ctx context.Context, method, path string, body any) (int, envelope, error) {
	status, env, err := c.call(ctx, method, path, "Bearer "+c.Token, body)
	if err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		return status, env, c.turnedAway(refusal(status, env))
	}
	return status, env, err
}

// turnedAway notes why New API does not accept the service's token, and returns it as the error.
func (c *Client) turnedAway(problem string) error {
	c.note(problem)
	return &ledger.Unauthorized{Message: problem}
}

// note keeps why New API last turned the token away ("" when it took it) and logs each change.
func (c *Client) note(problem string) {
	c.mu.Lock()
	was := c.refused
	c.refused = problem
	c.mu.Unlock()
	switch {
	case problem != "" && problem != was:
		log.Printf("New API does not accept the service's access token: %s", problem)
	case problem == "" && was != "":
		log.Printf("New API accepts the service's access token again")
	}
}

// refusal is New API's own words for an answer that is not a success.
func refusal(status int, env envelope) string {
	if env.Message != "" {
		return env.Message
	}
	return fmt.Sprintf("HTTP %d", status)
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
