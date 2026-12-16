// Package ledger keeps one balance per member and category beside New API.
//
// A category is a set of New API channels. Usage comes only from New API's own
// consume logs, so every amount is the amount New API billed. The ledger never
// sits in the request path: New API's gate plugin asks it whether a request may
// pass, and New API routes, forwards and bills as always.
package ledger

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

// New API log types the ledger reads.
const (
	logConsume = 2
	logRefund  = 6
)

// rescan is how many log ids behind the cursor are read again, at most once a second.
// PostgreSQL can commit a lower id after a higher one; a reader that only moves forward would miss that row.
const rescan = 200

type Options struct {
	Location  *time.Location // calendar of the periods
	HoldTTL   time.Duration  // a hold whose request never reports back ends after this
	HoldFloor int64          // lowest automatic hold, in quota units
	Unit      float64        // quota units in one US dollar, for the amounts in messages; 0: 500000
}

type Ledger struct {
	db  *pgxpool.Pool // the ledger's own schema
	src *pgxpool.Pool // New API's database, read only
	opt Options
	now func() time.Time

	// One request at a time: the service is the only writer of its schema (see Lock).
	mu        sync.Mutex
	cats      map[int]*Category
	byChannel map[int]*Category
	since     map[int]int64 // per channel: New API's last log id when it joined its category
	nextRoll  time.Time     // earliest period boundary or expiry still ahead; zero: look again
	lastScan  time.Time
	holds     map[holdKey][]time.Time
	ended     *recent
	autoHold  map[int]cachedHold
	routes    map[string]cachedRoutes
	wake      chan struct{} // tells the wallet pusher that there is work
}

type Category struct {
	ID       int        `json:"id"`
	Name     string     `json:"name"`
	Channels []int      `json:"channels"`
	Period   string     `json:"period"` // none, day, week, month
	Anchor   time.Time  `json:"anchor"`
	Carry    bool       `json:"carry"`
	Expires  *time.Time `json:"expires"`
	Total    int64      `json:"total"`
	Hold     int64      `json:"hold"`
}

type Account struct {
	ID         int64     `json:"id"`
	CategoryID int       `json:"category_id"`
	UserID     int       `json:"user_id"`
	Share      int64     `json:"share"`
	Balance    int64     `json:"balance"`
	PeriodNo   int       `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
	Since      int64     `json:"-"` // New API's last log id when the share was opened
}

func Open(ctx context.Context, db, src *pgxpool.Pool, opt Options) (*Ledger, error) {
	if opt.Location == nil {
		opt.Location = time.UTC
	}
	if opt.HoldTTL <= 0 {
		opt.HoldTTL = 10 * time.Minute
	}
	if opt.Unit <= 0 {
		opt.Unit = 500000
	}
	l := &Ledger{
		db: db, src: src, opt: opt, now: time.Now,
		holds: map[holdKey][]time.Time{}, ended: newRecent(20000),
		autoHold: map[int]cachedHold{}, routes: map[string]cachedRoutes{},
		wake: make(chan struct{}, 1),
	}
	// The schema is normally made beforehand, owned by the service's role, so that the role needs no
	// right to create schemas. In a database of its own the service makes it.
	var exists bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'quota')`).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if _, err := db.Exec(ctx, `CREATE SCHEMA quota`); err != nil {
			return nil, fmt.Errorf("the schema quota does not exist and cannot be created (run deploy/privileges.sql first): %w", err)
		}
	}
	if _, err := db.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	if err := l.CheckSource(ctx); err != nil {
		return nil, err
	}
	// History is not billed: the first start begins at the newest log row.
	if _, err := db.Exec(ctx, `INSERT INTO quota.meta (key, value)
		SELECT 'cursor', ($1::bigint)::text WHERE NOT EXISTS (SELECT 1 FROM quota.meta WHERE key = 'cursor')`, l.maxLogID(ctx)); err != nil {
		return nil, err
	}
	if err := l.reload(ctx); err != nil {
		return nil, err
	}
	return l, nil
}

// Lock takes a session lock that a second copy of the service cannot get.
// Two writers would each hold their own in-flight amounts and bill a log row twice as fast as the other skips it.
func Lock(ctx context.Context, conn *pgx.Conn) error {
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('newapi-quota'))`).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("another newapi-quota is already running on this database")
	}
	return nil
}

// required lists what the ledger reads from New API's database. A New API upgrade that renames one of
// these must stop the gate with a clear message, not bill wrongly.
var required = map[string][]string{
	"logs":      {"id", "user_id", "created_at", "type", "quota", "channel_id", "model_name", "request_id", "other"},
	"abilities": {"group", "model", "channel_id", "enabled"},
	"channels":  {"id", "name", "status", "group", "models"},
	"users":     {"id", "username", "display_name", "group", "role", "status", "quota"},
}

// CheckSource verifies that New API's tables still have the columns the ledger reads, and that the
// database role may read them.
func (l *Ledger) CheckSource(ctx context.Context) error {
	for table, columns := range required {
		// to_regclass finds the table the way the queries do, through the role's search path.
		rows, err := l.src.Query(ctx, `SELECT a.attname, has_column_privilege(a.attrelid, a.attnum, 'SELECT')
			FROM pg_attribute a WHERE a.attrelid = to_regclass($1) AND a.attnum > 0 AND NOT a.attisdropped`, table)
		if err != nil {
			return fmt.Errorf("read New API table %s: %w", table, err)
		}
		readable := map[string]bool{}
		for rows.Next() {
			var name string
			var ok bool
			if err := rows.Scan(&name, &ok); err != nil {
				rows.Close()
				return err
			}
			readable[name] = ok
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(readable) == 0 {
			return fmt.Errorf("New API table %s was not found (wrong database, or the role may not use its schema)", table)
		}
		for _, c := range columns {
			if ok, exists := readable[c]; !exists {
				return fmt.Errorf("New API table %s has no column %q: this New API version is not supported yet", table, c)
			} else if !ok {
				return fmt.Errorf("the database role may not read column %q of New API table %s", c, table)
			}
		}
	}
	return nil
}

func (l *Ledger) maxLogID(ctx context.Context) int64 {
	var id int64
	_ = l.src.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM logs`).Scan(&id)
	return id
}

// reload reads the categories again. Call it with mu held after any change to them.
func (l *Ledger) reload(ctx context.Context) error {
	rows, err := l.db.Query(ctx, `SELECT c.id, c.name, c.period, c.anchor, c.carry, c.expires, c.total, c.hold,
		COALESCE(array_agg(cc.channel_id ORDER BY cc.channel_id) FILTER (WHERE cc.channel_id IS NOT NULL), '{}')
		FROM quota.category c LEFT JOIN quota.category_channel cc ON cc.category_id = c.id
		WHERE c.closed_at IS NULL GROUP BY c.id ORDER BY c.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	cats, byChannel := map[int]*Category{}, map[int]*Category{}
	for rows.Next() {
		c := &Category{}
		var channels []int32
		if err := rows.Scan(&c.ID, &c.Name, &c.Period, &c.Anchor, &c.Carry, &c.Expires, &c.Total, &c.Hold, &channels); err != nil {
			return err
		}
		c.Channels = make([]int, len(channels))
		for i, ch := range channels {
			c.Channels[i] = int(ch)
			byChannel[int(ch)] = c
		}
		cats[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return err
	}
	since := map[int]int64{}
	joined, err := l.db.Query(ctx, `SELECT channel_id, since_log_id FROM quota.category_channel`)
	if err != nil {
		return err
	}
	defer joined.Close()
	for joined.Next() {
		var ch int32
		var id int64
		if err := joined.Scan(&ch, &id); err != nil {
			return err
		}
		since[int(ch)] = id
	}
	l.cats, l.byChannel, l.since, l.nextRoll = cats, byChannel, since, time.Time{}
	l.autoHold = map[int]cachedHold{}
	return joined.Err()
}

// head is the id of New API's newest log row. What a channel or a member used up to it was used before
// a change made now: before the channel joined its category, before the member had the share.
func (l *Ledger) head(ctx context.Context) (id int64, err error) {
	err = l.src.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM logs`).Scan(&id)
	return id, err
}

// Tick brings the ledger up to date: new log rows are booked and periods that ended are rolled over.
func (l *Ledger) Tick(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tick(ctx)
}

type logRow struct {
	id        int64
	user      int
	at        time.Time
	kind      int
	quota     int64
	channel   int
	model     string
	requestID string
}

func (l *Ledger) tick(ctx context.Context) error {
	now := l.now()
	tx, err := l.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var cursor int64
	if err := tx.QueryRow(ctx, `SELECT value::bigint FROM quota.meta WHERE key = 'cursor' FOR UPDATE`).Scan(&cursor); err != nil {
		return err
	}
	from := cursor
	if now.Sub(l.lastScan) >= time.Second {
		from = max(cursor-rescan, 0)
	}
	var booked []logRow
	mirrored := false
	for {
		rows, err := l.readLogs(ctx, from)
		if err != nil {
			return err
		}
		for _, r := range rows {
			from = r.id
			cat := l.byChannel[r.channel]
			if cat == nil || r.id <= l.since[r.channel] {
				continue // no category's channel, or not yet when the row was written
			}
			fresh, m, err := l.book(ctx, tx, cat, r)
			if err != nil {
				return err
			}
			mirrored = mirrored || m
			if fresh && r.kind == logConsume {
				booked = append(booked, r)
			}
		}
		if len(rows) < 1000 {
			break
		}
	}
	if from > cursor {
		if _, err := tx.Exec(ctx, `UPDATE quota.meta SET value = ($1::bigint)::text WHERE key = 'cursor'`, from); err != nil {
			return err
		}
	}
	if l.nextRoll.IsZero() || !now.Before(l.nextRoll) {
		m, err := l.rollAll(ctx, tx, now)
		if err != nil {
			return err
		}
		mirrored = mirrored || m
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if from != cursor || now.Sub(l.lastScan) >= time.Second {
		l.lastScan = now
	}
	// A billed request has ended: its hold is free. The report hook may have said so already.
	for _, r := range booked {
		cat := l.byChannel[r.channel]
		l.release(r.user, cat.ID, r.requestID)
		// A request dearer than the automatic hold raises it at once, not when the cached size is next read.
		if h, ok := l.autoHold[cat.ID]; ok && r.quota > h.size {
			h.size = r.quota
			l.autoHold[cat.ID] = h
		}
	}
	if mirrored {
		l.kick()
	}
	return nil
}

func (l *Ledger) readLogs(ctx context.Context, after int64) ([]logRow, error) {
	rows, err := l.src.Query(ctx, `SELECT id, user_id, created_at, type, quota, channel_id, COALESCE(model_name, ''), COALESCE(request_id, '')
		FROM logs WHERE id > $1 AND type IN ($2, $3) ORDER BY id LIMIT 1000`, after, logConsume, logRefund)
	if err != nil {
		return nil, fmt.Errorf("read New API logs: %w", err)
	}
	defer rows.Close()
	var out []logRow
	for rows.Next() {
		var r logRow
		var unix, channel *int64
		if err := rows.Scan(&r.id, &r.user, &unix, &r.kind, &r.quota, &channel, &r.model, &r.requestID); err != nil {
			return nil, err
		}
		if unix != nil {
			r.at = time.Unix(*unix, 0)
		}
		if channel != nil {
			r.channel = int(*channel)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// book enters one log row. fresh is false when the row was booked before.
func (l *Ledger) book(ctx context.Context, tx pgx.Tx, cat *Category, r logRow) (fresh, mirrored bool, err error) {
	var seen bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM quota.entry WHERE log_id = $1)
		OR EXISTS (SELECT 1 FROM quota.stray WHERE log_id = $1)`, r.id).Scan(&seen); err != nil || seen {
		return false, false, err
	}
	amount, kind := -r.quota, "usage"
	if r.kind == logRefund {
		amount, kind = r.quota, "refund"
	}
	a, err := l.account(ctx, tx, cat.ID, r.user)
	if err != nil {
		return false, false, err
	}
	if a == nil || r.id <= a.Since {
		// No share, or none yet when the row was written: the wallet as it then was paid for it.
		_, err = tx.Exec(ctx, `INSERT INTO quota.stray (log_id, category_id, user_id, channel_id, amount, model, at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, r.id, cat.ID, r.user, r.channel, -amount, r.model, r.at)
		return true, false, err
	}
	// Usage after a period boundary belongs to the new period, also when the service was down across it.
	mirrored, err = l.roll(ctx, tx, cat, a, r.at)
	if err != nil {
		return false, false, err
	}
	_, err = l.post(ctx, tx, a, entry{kind: kind, amount: amount, at: r.at, logID: &r.id, channel: &r.channel, model: r.model, requestID: r.requestID})
	return true, mirrored, err
}

// account returns the member's open share of a category, locked for this transaction; nil if he has none.
func (l *Ledger) account(ctx context.Context, tx pgx.Tx, category, user int) (*Account, error) {
	a := &Account{}
	err := tx.QueryRow(ctx, `SELECT id, category_id, user_id, share, balance, period_no, created_at, since_log_id FROM quota.account
		WHERE category_id = $1 AND user_id = $2 AND closed_at IS NULL FOR UPDATE`, category, user).
		Scan(&a.ID, &a.CategoryID, &a.UserID, &a.Share, &a.Balance, &a.PeriodNo, &a.CreatedAt, &a.Since)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

type entry struct {
	kind      string
	amount    int64
	at        time.Time
	logID     *int64
	channel   *int
	model     string
	requestID string
	note      string
	actor     *int
	mirror    bool // also change the member's New API wallet by this amount
}

// post writes one entry and moves the balance with it.
func (l *Ledger) post(ctx context.Context, tx pgx.Tx, a *Account, e entry) (int64, error) {
	a.Balance += e.amount
	var id int64
	err := tx.QueryRow(ctx, `INSERT INTO quota.entry (account_id, kind, amount, balance, at, log_id, channel_id, model, request_id, note, actor)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), $10, $11) RETURNING id`,
		a.ID, e.kind, e.amount, a.Balance, e.at, e.logID, e.channel, e.model, e.requestID, e.note, e.actor).Scan(&id)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `UPDATE quota.account SET balance = $1, period_no = $2, share = $3 WHERE id = $4`,
		a.Balance, a.PeriodNo, a.Share, a.ID); err != nil {
		return 0, err
	}
	if e.mirror && e.amount != 0 {
		_, err = tx.Exec(ctx, `INSERT INTO quota.wallet_op (user_id, amount, entry_id) VALUES ($1, $2, $3)`, a.UserID, e.amount, id)
	}
	return id, err
}

// roll applies to one account every period boundary up to t.
//
// A category that starts again each period sets the balance back to the share: what was left ends,
// and an overshoot is forgiven, because the member's wallet has already paid for it. A category that
// carries over adds the share to whatever is there, a debt included.
func (l *Ledger) roll(ctx context.Context, tx pgx.Tx, cat *Category, a *Account, t time.Time) (mirrored bool, err error) {
	if cat.Period == "none" {
		if cat.Expires == nil || t.Before(*cat.Expires) || a.PeriodNo != 0 {
			return false, nil
		}
		a.PeriodNo = 1 // ended
		if a.Balance == 0 {
			_, err = tx.Exec(ctx, `UPDATE quota.account SET period_no = 1 WHERE id = $1`, a.ID)
			return false, err
		}
		_, err = l.post(ctx, tx, a, entry{kind: "reset", amount: -a.Balance, at: *cat.Expires, note: "到期", mirror: true})
		return true, err
	}
	for {
		start := boundary(cat.Anchor, cat.Period, a.PeriodNo+1, l.opt.Location)
		if start.After(t) {
			return mirrored, nil
		}
		a.PeriodNo++
		if !cat.Carry && a.Balance != 0 {
			if _, err = l.post(ctx, tx, a, entry{kind: "reset", amount: -a.Balance, at: start, note: "周期结束", mirror: true}); err != nil {
				return mirrored, err
			}
			mirrored = true
		}
		if a.Share == 0 {
			if _, err = tx.Exec(ctx, `UPDATE quota.account SET period_no = $1 WHERE id = $2`, a.PeriodNo, a.ID); err != nil {
				return mirrored, err
			}
			continue
		}
		if _, err = l.post(ctx, tx, a, entry{kind: "grant", amount: a.Share, at: start, note: "周期发放", mirror: true}); err != nil {
			return mirrored, err
		}
		mirrored = true
	}
}

// rollAll rolls every open account up to now and finds the next boundary.
func (l *Ledger) rollAll(ctx context.Context, tx pgx.Tx, now time.Time) (mirrored bool, err error) {
	rows, err := tx.Query(ctx, `SELECT id, category_id, user_id, share, balance, period_no, created_at FROM quota.account
		WHERE closed_at IS NULL ORDER BY id FOR UPDATE`)
	if err != nil {
		return false, err
	}
	var accounts []*Account
	for rows.Next() {
		a := &Account{}
		if err := rows.Scan(&a.ID, &a.CategoryID, &a.UserID, &a.Share, &a.Balance, &a.PeriodNo, &a.CreatedAt); err != nil {
			rows.Close()
			return false, err
		}
		accounts = append(accounts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	next := now.Add(24 * time.Hour)
	for _, a := range accounts {
		cat := l.cats[a.CategoryID]
		if cat == nil {
			continue
		}
		m, err := l.roll(ctx, tx, cat, a, now)
		if err != nil {
			return false, err
		}
		mirrored = mirrored || m
		switch {
		case cat.Period != "none":
			if b := boundary(cat.Anchor, cat.Period, a.PeriodNo+1, l.opt.Location); b.Before(next) {
				next = b
			}
		case cat.Expires != nil && a.PeriodNo == 0 && cat.Expires.Before(next):
			next = *cat.Expires
		}
	}
	l.nextRoll = next
	return mirrored, nil
}

// kick wakes the wallet pusher.
func (l *Ledger) kick() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// recent remembers the last n strings it was given.
type recent struct {
	set   map[string]struct{}
	order []string
	next  int
}

func newRecent(n int) *recent { return &recent{set: map[string]struct{}{}, order: make([]string, n)} }

// add reports whether s is new.
func (r *recent) add(s string) bool {
	if _, ok := r.set[s]; ok {
		return false
	}
	if old := r.order[r.next]; old != "" {
		delete(r.set, old)
	}
	r.order[r.next] = s
	r.set[s] = struct{}{}
	r.next = (r.next + 1) % len(r.order)
	return true
}
