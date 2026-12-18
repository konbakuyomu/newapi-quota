// newapi-quota keeps separate quotas per category of channels beside a New API instance.
// See the README for what it does and how it is deployed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zone files

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
	"github.com/konbakuyomu/newapi-quota/internal/newapi"
	"github.com/konbakuyomu/newapi-quota/internal/web"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if err := run(); err != nil {
		log.Fatalf("newapi-quota: %v", err)
	}
}

func run() error {
	dsn, err := need("DATABASE_URL")
	if err != nil {
		return err
	}
	srcDSN := env("NEWAPI_DATABASE_URL", dsn)
	base, err := need("NEWAPI_URL")
	if err != nil {
		return err
	}
	token, err := secret("NEWAPI_TOKEN")
	if err != nil {
		return err
	}
	gateSecret, err := secret("GATE_SECRET")
	if err != nil {
		return err
	}
	if len(gateSecret) < 24 {
		return errors.New("GATE_SECRET must be at least 24 characters")
	}
	location, err := time.LoadLocation(env("QUOTA_TIMEZONE", "Asia/Shanghai"))
	if err != nil {
		return fmt.Errorf("QUOTA_TIMEZONE: %w", err)
	}
	holdTTL, err := time.ParseDuration(env("HOLD_TTL", "10m"))
	if err != nil {
		return fmt.Errorf("HOLD_TTL: %w", err)
	}
	holdFloor, err := strconv.ParseInt(env("HOLD_FLOOR", "5000"), 10, 64)
	if err != nil || holdFloor < 0 {
		return errors.New("HOLD_FLOOR must be a number of quota units, 0 or more")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// One connection holds the lock that keeps a second copy from starting. Losing it ends the process.
	lock, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the database: %w", err)
	}
	defer lock.Close(context.Background())
	if err := ledger.Lock(ctx, lock); err != nil {
		return err
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	src := db
	if srcDSN != dsn {
		if src, err = pgxpool.New(ctx, srcDSN); err != nil {
			return err
		}
		defer src.Close()
	}

	api := newapi.New(base, token)
	var status newapi.Status
	for {
		if status, err = api.Status(ctx); err == nil {
			break
		}
		log.Printf("New API is not ready: %v", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	log.Printf("New API %s, %.0f quota units per dollar", status.Version, status.QuotaPerUnit)

	book, err := ledger.Open(ctx, db, src, ledger.Options{Location: location, HoldTTL: holdTTL, HoldFloor: holdFloor, Unit: status.QuotaPerUnit})
	if err != nil {
		return err
	}
	server := &web.Server{
		Ledger: book, API: api, Secret: gateSecret, Unit: status.QuotaPerUnit, Version: status.Version, Location: location,
	}

	failed := make(chan error, 4)
	go watchToken(ctx, api, book)
	go func() {
		// Balances and periods stay current also when nobody is asking.
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := book.Tick(ctx); err != nil && ctx.Err() == nil {
					log.Printf("tick: %v", err)
				}
				if err := lock.Ping(ctx); err != nil && ctx.Err() == nil {
					failed <- fmt.Errorf("lost the database connection that holds the single-instance lock: %w", err)
					return
				}
			}
		}
	}()
	servers := []*http.Server{
		{Addr: env("LISTEN", ":8080"), Handler: server.Web(), ReadHeaderTimeout: 10 * time.Second},
		{Addr: env("GATE_LISTEN", ":8081"), Handler: server.Gate(), ReadHeaderTimeout: 10 * time.Second},
	}
	for _, s := range servers {
		go func() {
			if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				failed <- err
			}
		}()
	}
	log.Printf("pages on %s, gate on %s, periods in %s", servers[0].Addr, servers[1].Addr, location)

	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(end)
	}
	return err
}

// watchToken starts the wallet changes once New API accepts the service's own token, then asks
// again now and then, so that the administrator page shows a token that has expired or was revoked.
// The gate and the pages do not use the token: they run whatever New API says about it.
func watchToken(ctx context.Context, api *newapi.Client, book *ledger.Ledger) {
	started, last := false, ""
	for {
		self, err := api.Self(ctx)
		switch {
		case err == nil && !started:
			started = true
			log.Printf("acting as %q (user %d) in New API", self.Username, self.ID)
			if self.Role < 100 {
				log.Printf("note: %q is not the root user, so New API will refuse wallet changes for other administrators", self.Username)
			}
			go book.RunWallet(ctx, api, self.ID)
		case err != nil && !started && err.Error() != last && ctx.Err() == nil:
			log.Printf("wallet changes wait: %v", err)
		}
		last = ""
		if err != nil {
			last = err.Error()
		}
		wait := 30 * time.Second
		if started {
			wait = 10 * time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func env(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func need(name string) (string, error) {
	if v := env(name, ""); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is not set", name)
}

// secret reads NAME, or the file that NAME_FILE names.
func secret(name string) (string, error) {
	if v := env(name, ""); v != "" {
		return v, nil
	}
	path := env(name+"_FILE", "")
	if path == "" {
		return "", fmt.Errorf("set %s or %s_FILE", name, name)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if v := strings.TrimSpace(string(raw)); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is empty", path)
}
