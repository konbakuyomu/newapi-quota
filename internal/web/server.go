// Package web serves the gate that New API's plugin calls, and the pages and API for people.
package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/konbakuyomu/newapi-quota/internal/ledger"
	"github.com/konbakuyomu/newapi-quota/internal/newapi"
)

//go:embed static
var static embed.FS

type Server struct {
	Ledger   *ledger.Ledger
	API      *newapi.Client
	Secret   string         // what the gate plugin sends as its bearer token
	Unit     float64        // quota units in one US dollar
	Version  string         // New API's version at start, shown to the administrator
	Location *time.Location // the calendar of the periods; times typed on the pages are read in it

	mu       sync.Mutex
	visitors map[[32]byte]visitor
}

type visitor struct {
	user  newapi.User
	until time.Time
}

// Gate is for New API only. Keep it off the public address.
func (s *Server) Gate() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Ledger.Tick(r.Context()); err != nil {
			log.Printf("healthz: %v", err)
			reply(w, http.StatusServiceUnavailable, map[string]any{"ok": false})
			return
		}
		reply(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /gate/check", s.plugin(s.check))
	mux.HandleFunc("POST /gate/report", s.plugin(s.report))
	return mux
}

func (s *Server) plugin(next http.HandlerFunc) http.HandlerFunc {
	want := []byte("Bearer " + s.Secret)
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			reply(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) check(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	user, err := strconv.Atoi(q.Get("user"))
	if err != nil || user <= 0 {
		reply(w, http.StatusBadRequest, map[string]any{"error": "user"})
		return
	}
	channel, _ := strconv.Atoi(q.Get("channel"))
	attempt, _ := strconv.Atoi(q.Get("attempt"))
	v, err := s.Ledger.Check(r.Context(), ledger.CheckRequest{
		User: user, Channel: channel, Group: q.Get("group"), Model: q.Get("model"), Stage: q.Get("stage"), Attempt: attempt,
	})
	if err != nil {
		// No verdict: the plugin refuses the request (or lets it through, if it is configured to).
		log.Printf("check: %v", err)
		reply(w, http.StatusServiceUnavailable, map[string]any{"error": "ledger unavailable"})
		return
	}
	reply(w, http.StatusOK, v)
}

func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	var in ledger.Report
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		reply(w, http.StatusBadRequest, map[string]any{"error": "body"})
		return
	}
	if err := s.Ledger.Report(r.Context(), in); err != nil {
		log.Printf("report: %v", err)
		reply(w, http.StatusServiceUnavailable, map[string]any{"error": "ledger unavailable"})
		return
	}
	reply(w, http.StatusOK, map[string]any{"ok": true})
}

// Web is for browsers: the member page, the administrator page and their API. It is meant to be
// reached under New API's own address (a path the reverse proxy sends here), so that the visitor's
// New API login identifies him.
func (s *Server) Web() http.Handler {
	files, _ := fs.Sub(static, "static")
	mux := http.NewServeMux()
	page := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, files, name)
		}
	}
	mux.HandleFunc("GET /{$}", page("me.html"))
	mux.HandleFunc("GET /admin", page("admin.html"))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))

	mux.HandleFunc("GET /api/me", s.signedIn(false, s.me))
	mux.HandleFunc("GET /api/me/entries", s.signedIn(false, s.myEntries))
	mux.HandleFunc("GET /api/admin/overview", s.signedIn(true, s.overview))
	mux.HandleFunc("POST /api/admin/category", s.signedIn(true, s.saveCategory))
	mux.HandleFunc("DELETE /api/admin/category/{id}", s.signedIn(true, s.closeCategory))
	mux.HandleFunc("POST /api/admin/account", s.signedIn(true, s.openAccount))
	mux.HandleFunc("POST /api/admin/accounts", s.signedIn(true, s.openAccounts))
	mux.HandleFunc("POST /api/admin/account/{id}/share", s.signedIn(true, s.setShare))
	mux.HandleFunc("POST /api/admin/account/{id}/adjust", s.signedIn(true, s.adjust))
	mux.HandleFunc("DELETE /api/admin/account/{id}", s.signedIn(true, s.closeAccount))
	mux.HandleFunc("GET /api/admin/account/{id}/entries", s.signedIn(true, s.entries))
	mux.HandleFunc("POST /api/admin/wallet/{id}/retry", s.signedIn(true, s.retryWallet))
	mux.HandleFunc("POST /api/admin/wallet/{id}/drop", s.signedIn(true, s.dropWallet))
	mux.HandleFunc("GET /api/admin/gates", s.signedIn(true, s.gates))
	mux.HandleFunc("POST /api/admin/channel/{id}/gate", s.signedIn(true, s.bindGate))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

type handler func(w http.ResponseWriter, r *http.Request, who newapi.User) error

// signedIn finds out from New API who is asking. The pages send the dashboard access token of the
// visitor's own login; nothing else identifies a person here.
func (s *Server) signedIn(admin bool, next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		values := r.Header.Values("Authorization")
		if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
			reply(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
			return
		}
		who, ok, err := s.visitor(r.Context(), values[0])
		switch {
		case err != nil:
			log.Printf("visitor: %v", err)
			reply(w, http.StatusBadGateway, map[string]any{"error": "暂时无法确认登录状态"})
			return
		case !ok:
			reply(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
			return
		case admin && who.Role < newapi.Admin:
			reply(w, http.StatusForbidden, map[string]any{"error": "只有管理员可以操作"})
			return
		}
		if r.Method != http.MethodGet {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		}
		err = next(w, r, who)
		var invalid ledger.Invalid
		switch {
		case err == nil:
		case errors.As(err, &invalid):
			reply(w, http.StatusBadRequest, map[string]any{"error": string(invalid)})
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			reply(w, http.StatusInternalServerError, map[string]any{"error": "额度服务出错了，请看服务日志"})
		}
	}
}

// visitor asks New API, and remembers the answer for a short while so a page load is one question.
func (s *Server) visitor(ctx context.Context, authorization string) (newapi.User, bool, error) {
	key := sha256.Sum256([]byte(authorization))
	now := time.Now()
	s.mu.Lock()
	if v, ok := s.visitors[key]; ok && now.Before(v.until) {
		s.mu.Unlock()
		return v.user, true, nil
	}
	s.mu.Unlock()
	user, ok, err := s.API.Visitor(ctx, authorization)
	if err != nil || !ok {
		return user, false, err
	}
	s.mu.Lock()
	if s.visitors == nil || len(s.visitors) > 1000 {
		s.visitors = map[[32]byte]visitor{}
	}
	s.visitors[key] = visitor{user, now.Add(20 * time.Second)}
	s.mu.Unlock()
	return user, true, nil
}

// share is what a member sees of one category: his own numbers, nothing about the others.
type share struct {
	Name      string     `json:"name"`
	Period    string     `json:"period"`
	Carry     bool       `json:"carry"`
	PeriodEnd *time.Time `json:"period_end"`
	Expired   bool       `json:"expired"`
	Share     int64      `json:"share"`
	Balance   int64      `json:"balance"`
	Used      int64      `json:"used"`
	InFlight  int        `json:"in_flight"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	view, err := s.Ledger.Overview(r.Context(), who.ID)
	if err != nil {
		return err
	}
	now := time.Now()
	shares := []share{}
	for _, c := range view.Categories {
		for _, a := range c.Accounts {
			shares = append(shares, share{
				Name: c.Name, Period: c.Period, Carry: c.Carry, PeriodEnd: c.PeriodEnd,
				Expired: c.Period == "none" && c.Expires != nil && !now.Before(*c.Expires),
				Share:   a.Share, Balance: a.Balance, Used: a.Used, InFlight: a.InFlight,
			})
		}
	}
	reply(w, http.StatusOK, map[string]any{
		"user": who, "admin": who.Role >= newapi.Admin, "unit": s.Unit, "zone": s.Location.String(),
		"categories": shares, "now": now,
	})
	return nil
}

func (s *Server) myEntries(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	entries, err := s.Ledger.Entries(r.Context(), 0, who.ID, before, 50)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]any{"entries": entries})
	return nil
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	view, err := s.Ledger.Overview(r.Context(), 0)
	if err != nil {
		return err
	}
	members, channels, err := s.Ledger.Directory(r.Context())
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]any{
		"user": who, "unit": s.Unit, "zone": s.Location.String(), "newapi_version": s.Version, "now": time.Now(),
		"categories": view.Categories, "stray": view.Stray, "wallet_ops": view.WalletOps, "cursor": view.Cursor,
		"members": members, "channels": channels, "token_problem": s.API.TokenProblem(),
	})
	return nil
}

func (s *Server) saveCategory(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	var in struct {
		ledger.CategoryInput
		// Times as typed on the page, without a zone: they are read in the service's own.
		AnchorLocal  string `json:"anchor_local"`
		ExpiresLocal string `json:"expires_local"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return ledger.Invalid("请求内容不是有效的 JSON")
	}
	for _, f := range []struct {
		text string
		into **time.Time
	}{{in.AnchorLocal, &in.Anchor}, {in.ExpiresLocal, &in.Expires}} {
		if f.text == "" {
			continue
		}
		t, err := time.ParseInLocation("2006-01-02T15:04", f.text, s.Location)
		if err != nil {
			return ledger.Invalid("时间的格式不对：" + f.text)
		}
		*f.into = &t
	}
	id, err := s.Ledger.SaveCategory(r.Context(), in.CategoryInput)
	if err != nil {
		return err
	}
	log.Printf("admin %d (%s) saved category %d %q", who.ID, who.Username, id, in.Name)
	reply(w, http.StatusOK, map[string]any{"id": id})
	return nil
}

func (s *Server) closeCategory(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.Atoi(r.PathValue("id"))
	if err := s.Ledger.CloseCategory(r.Context(), id); err != nil {
		return err
	}
	log.Printf("admin %d (%s) removed category %d", who.ID, who.Username, id)
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) openAccount(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	var in ledger.AccountInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return ledger.Invalid("请求内容不是有效的 JSON")
	}
	if in.UserID <= 0 {
		return ledger.Invalid("请选择成员")
	}
	id, err := s.Ledger.OpenAccount(r.Context(), in, who.ID)
	if err != nil {
		return err
	}
	log.Printf("admin %d (%s) gave user %d a share of %d in category %d", who.ID, who.Username, in.UserID, in.Share, in.CategoryID)
	reply(w, http.StatusOK, map[string]any{"id": id})
	return nil
}

// openAccounts gives the same share to several members at once: the members of a user group, as the page picks them.
func (s *Server) openAccounts(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	var in struct {
		CategoryID int   `json:"category_id"`
		Share      int64 `json:"share"`
		UserIDs    []int `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return ledger.Invalid("请求内容不是有效的 JSON")
	}
	if len(in.UserIDs) == 0 || len(in.UserIDs) > 500 {
		return ledger.Invalid("一次添加 1 到 500 个成员")
	}
	ins := make([]ledger.AccountInput, len(in.UserIDs))
	for i, user := range in.UserIDs {
		if user <= 0 {
			return ledger.Invalid("请选择成员")
		}
		ins[i] = ledger.AccountInput{CategoryID: in.CategoryID, UserID: user, Share: in.Share}
	}
	ids, err := s.Ledger.OpenAccounts(r.Context(), ins, who.ID)
	if err != nil {
		return err
	}
	log.Printf("admin %d (%s) gave users %v a share of %d each in category %d", who.ID, who.Username, in.UserIDs, in.Share, in.CategoryID)
	reply(w, http.StatusOK, map[string]any{"ids": ids})
	return nil
}

func (s *Server) setShare(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Share int64 `json:"share"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return ledger.Invalid("请求内容不是有效的 JSON")
	}
	if err := s.Ledger.SetShare(r.Context(), id, in.Share, who.ID); err != nil {
		return err
	}
	log.Printf("admin %d (%s) set the share of account %d to %d", who.ID, who.Username, id, in.Share)
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) adjust(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var in struct {
		Amount int64  `json:"amount"`
		Note   string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		return ledger.Invalid("请求内容不是有效的 JSON")
	}
	if len([]rune(in.Note)) > 200 {
		return ledger.Invalid("备注最多 200 个字")
	}
	if err := s.Ledger.Adjust(r.Context(), id, in.Amount, in.Note, who.ID); err != nil {
		return err
	}
	log.Printf("admin %d (%s) adjusted account %d by %+d", who.ID, who.Username, id, in.Amount)
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) closeAccount(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.Ledger.CloseAccount(r.Context(), id, who.ID); err != nil {
		return err
	}
	log.Printf("admin %d (%s) removed account %d", who.ID, who.Username, id)
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) entries(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if id <= 0 {
		return ledger.Invalid("这个份额不存在")
	}
	entries, err := s.Ledger.Entries(r.Context(), id, 0, before, 100)
	if err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]any{"entries": entries})
	return nil
}

func (s *Server) retryWallet(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.Ledger.RetryWallet(r.Context(), id); err != nil {
		return err
	}
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) dropWallet(w http.ResponseWriter, r *http.Request, who newapi.User) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.Ledger.DropWallet(r.Context(), id, who.ID); err != nil {
		return err
	}
	log.Printf("admin %d (%s) gave up wallet change %d", who.ID, who.Username, id)
	reply(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
