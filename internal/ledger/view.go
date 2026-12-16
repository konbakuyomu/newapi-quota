package ledger

import (
	"context"
	"time"
)

// What the pages show. Reading does not change anything except bringing the ledger up to date first.

type AccountView struct {
	Account
	Used     int64 `json:"used"`      // billed in the current period (since the opening when there is no period)
	InFlight int   `json:"in_flight"` // requests let through and not settled yet
}

type CategoryView struct {
	Category
	Granted     int64         `json:"granted"` // sum of the open shares
	HoldSize    int64         `json:"hold_size"`
	PeriodStart *time.Time    `json:"period_start"`
	PeriodEnd   *time.Time    `json:"period_end"` // next grant, or the expiry
	Accounts    []AccountView `json:"accounts"`
}

type Stray struct {
	CategoryID int       `json:"category_id"`
	UserID     int       `json:"user_id"`
	Amount     int64     `json:"amount"`
	Requests   int       `json:"requests"`
	Last       time.Time `json:"last"`
}

type Overview struct {
	Categories []CategoryView `json:"categories"`
	Stray      []Stray        `json:"stray"`
	WalletOps  []WalletOp     `json:"wallet_ops"` // not done yet, or failed
	Cursor     int64          `json:"cursor"`
}

// Overview is everything the administrator page lists. user 0 means every member; otherwise only that member's shares.
func (l *Ledger) Overview(ctx context.Context, user int) (*Overview, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.tick(ctx); err != nil {
		return nil, err
	}
	now := l.now()
	out := &Overview{Categories: []CategoryView{}, Stray: []Stray{}, WalletOps: []WalletOp{}}
	index := map[int]int{}
	for _, c := range l.sortedCategories() {
		v := CategoryView{Category: *c, Accounts: []AccountView{}}
		if c.Period != "none" {
			no := periodAt(c.Anchor, c.Period, now, l.opt.Location)
			start, end := boundary(c.Anchor, c.Period, no, l.opt.Location), boundary(c.Anchor, c.Period, no+1, l.opt.Location)
			v.PeriodStart, v.PeriodEnd = &start, &end
		} else {
			v.PeriodEnd = c.Expires
		}
		size, err := l.holdSize(ctx, c)
		if err != nil {
			return nil, err
		}
		v.HoldSize = size
		index[c.ID] = len(out.Categories)
		out.Categories = append(out.Categories, v)
	}
	rows, err := l.db.Query(ctx, `SELECT a.id, a.category_id, a.user_id, a.share, a.balance, a.created_at,
		COALESCE((SELECT sum(-e.amount) FROM quota.entry e WHERE e.account_id = a.id AND e.kind IN ('usage', 'refund')
			AND e.id > COALESCE((SELECT max(g.id) FROM quota.entry g WHERE g.account_id = a.id AND g.kind IN ('opening', 'grant')), 0)), 0)
		FROM quota.account a WHERE a.closed_at IS NULL AND ($1 = 0 OR a.user_id = $1) ORDER BY a.user_id, a.id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a AccountView
		if err := rows.Scan(&a.ID, &a.CategoryID, &a.UserID, &a.Share, &a.Balance, &a.CreatedAt, &a.Used); err != nil {
			return nil, err
		}
		i, ok := index[a.CategoryID]
		if !ok {
			continue
		}
		for _, until := range l.holds[holdKey{a.UserID, a.CategoryID}] {
			if until.After(now) {
				a.InFlight++
			}
		}
		out.Categories[i].Granted += a.Share
		out.Categories[i].Accounts = append(out.Categories[i].Accounts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if user != 0 {
		// A member sees only the categories he holds a share of.
		mine := out.Categories[:0]
		for _, c := range out.Categories {
			if len(c.Accounts) > 0 {
				mine = append(mine, c)
			}
		}
		out.Categories = mine
		return out, nil
	}
	if err := l.db.QueryRow(ctx, `SELECT value::bigint FROM quota.meta WHERE key = 'cursor'`).Scan(&out.Cursor); err != nil {
		return nil, err
	}
	strays, err := l.db.Query(ctx, `SELECT category_id, user_id, sum(amount), count(*), max(at) FROM quota.stray
		GROUP BY category_id, user_id ORDER BY max(at) DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer strays.Close()
	for strays.Next() {
		var s Stray
		if err := strays.Scan(&s.CategoryID, &s.UserID, &s.Amount, &s.Requests, &s.Last); err != nil {
			return nil, err
		}
		out.Stray = append(out.Stray, s)
	}
	if err := strays.Err(); err != nil {
		return nil, err
	}
	out.WalletOps, err = l.walletOps(ctx)
	return out, err
}

func (l *Ledger) sortedCategories() []*Category {
	out := make([]*Category, 0, len(l.cats))
	for _, c := range l.cats {
		out = append(out, c)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID < out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

type Entry struct {
	ID        int64     `json:"id"`
	AccountID int64     `json:"account_id"`
	Category  string    `json:"category"`
	Kind      string    `json:"kind"`
	Amount    int64     `json:"amount"`
	Balance   int64     `json:"balance"`
	At        time.Time `json:"at"`
	Model     *string   `json:"model"`
	Note      string    `json:"note"`
	Actor     *int      `json:"actor,omitempty"`
}

// Entries lists the newest entries: of one account (the administrator), or of all of one member's accounts.
// before 0 starts at the newest; otherwise it continues below that entry id.
func (l *Ledger) Entries(ctx context.Context, account int64, user int, before int64, limit int) ([]Entry, error) {
	rows, err := l.db.Query(ctx, `SELECT e.id, e.account_id, c.name, e.kind, e.amount, e.balance, e.at, e.model, e.note, e.actor
		FROM quota.entry e JOIN quota.account a ON a.id = e.account_id JOIN quota.category c ON c.id = a.category_id
		WHERE ($1 = 0 OR e.account_id = $1) AND ($2 = 0 OR a.user_id = $2) AND ($3 = 0 OR e.id < $3)
		ORDER BY e.id DESC LIMIT $4`, account, user, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.AccountID, &e.Category, &e.Kind, &e.Amount, &e.Balance, &e.At, &e.Model, &e.Note, &e.Actor); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type Member struct {
	ID          int    `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Group       string `json:"group"`
	Role        int    `json:"role"`
	Status      int    `json:"status"`
	Wallet      int64  `json:"wallet"`
}

type Channel struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Group  string `json:"group"`
	Status int    `json:"status"`
	Models string `json:"models"`
}

// Directory reads New API's users and channels, for the pickers and for showing names beside ids.
// It never reads a channel key or a password: the database role has no right to those columns.
func (l *Ledger) Directory(ctx context.Context) ([]Member, []Channel, error) {
	members, channels := []Member{}, []Channel{}
	rows, err := l.src.Query(ctx, `SELECT id, username, COALESCE(display_name, ''), COALESCE("group", ''), role, status, quota
		FROM users WHERE status <> 0 ORDER BY id LIMIT 5000`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Username, &m.DisplayName, &m.Group, &m.Role, &m.Status, &m.Wallet); err != nil {
			return nil, nil, err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows2, err := l.src.Query(ctx, `SELECT id, COALESCE(name, ''), COALESCE("group", ''), status, COALESCE(models, '') FROM channels ORDER BY id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows2.Close()
	for rows2.Next() {
		var c Channel
		if err := rows2.Scan(&c.ID, &c.Name, &c.Group, &c.Status, &c.Models); err != nil {
			return nil, nil, err
		}
		channels = append(channels, c)
	}
	return members, channels, rows2.Err()
}
