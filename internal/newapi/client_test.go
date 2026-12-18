package newapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
)

func TestTheServicesToken(t *testing.T) {
	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer nap_service" {
			t.Errorf("%s %s sent %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := New(srv.URL, "nap_service")
	ctx := context.Background()
	answer := func(s int, b string) { status, body = s, b }
	kind := func(err error) string {
		var unauthorized *ledger.Unauthorized
		var rejected *ledger.Rejected
		switch {
		case err == nil:
			return "ok"
		case errors.As(err, &unauthorized):
			return "unauthorized"
		case errors.As(err, &rejected):
			return "rejected"
		}
		return "unknown"
	}
	check := func(name, got, want, problem string) {
		t.Helper()
		if got != want || !strings.Contains(c.TokenProblem(), problem) || (problem == "" && c.TokenProblem() != "") {
			t.Errorf("%s: %s with the problem %q, want %s with %q", name, got, c.TokenProblem(), want, problem)
		}
	}

	answer(http.StatusUnauthorized, `{"success":false,"message":"Unauthorized, the access token has expired","code":"ACCESS_TOKEN_EXPIRED"}`)
	_, err := c.Self(ctx)
	check("expired, asking who it is", kind(err), "unauthorized", "the access token has expired")
	check("expired, changing a wallet", kind(c.AdjustWallet(ctx, 5, 100)), "unauthorized", "the access token has expired")

	answer(http.StatusForbidden, `{"success":false,"message":"Forbidden, missing access token scope","code":"ACCESS_TOKEN_SCOPE_DENIED"}`)
	check("without the scope", kind(c.AdjustWallet(ctx, 5, 100)), "unauthorized", "missing access token scope")

	answer(http.StatusOK, `{"success":false,"message":"User does not exist"}`)
	check("the change refused, the token taken", kind(c.AdjustWallet(ctx, 5, 100)), "rejected", "")

	answer(http.StatusBadGateway, `bad gateway`)
	check("no verdict on the token", kind(c.AdjustWallet(ctx, 5, 100)), "unknown", "")
	answer(http.StatusTooManyRequests, `{"success":false,"message":"rate limited"}`)
	_, err = c.Self(ctx)
	check("too many requests says nothing about the token", kind(err), "unknown", "")

	answer(http.StatusOK, `{"success":true,"data":{"id":3,"username":"helper","role":1,"status":1}}`)
	_, err = c.Self(ctx)
	check("a member's token", kind(err), "unauthorized", "not an administrator")

	answer(http.StatusOK, `{"success":true,"data":{"id":1,"username":"root","role":100,"status":1}}`)
	self, err := c.Self(ctx)
	check("an administrator's token", kind(err), "ok", "")
	if self.ID != 1 {
		t.Errorf("self is user %d, want 1", self.ID)
	}
	answer(http.StatusOK, `{"success":true}`)
	check("a wallet change", kind(c.AdjustWallet(ctx, 5, -100)), "ok", "")
}
