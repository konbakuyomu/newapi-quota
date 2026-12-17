package ledger

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Invalid is a request the administrator can correct; its text is shown to him as it is.
type Invalid string

func (e Invalid) Error() string { return string(e) }

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

type CategoryInput struct {
	ID       int        `json:"id"` // 0 creates
	Name     string     `json:"name"`
	Channels []int      `json:"channels"`
	Period   string     `json:"period"`
	Anchor   *time.Time `json:"anchor"`
	Carry    bool       `json:"carry"`
	Expires  *time.Time `json:"expires"`
	Total    int64      `json:"total"`
	Hold     int64      `json:"hold"`
}

// change runs one administrator action: on current balances, in one transaction, with the category list read again after it.
func (l *Ledger) change(ctx context.Context, do func(tx pgx.Tx, now time.Time, head int64) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	// head is read before the tick, so the tick has entered every row up to it the old way and no row
	// falls between the two: a channel that changes category loses none of its use.
	head, err := l.head(ctx)
	if err != nil {
		return err
	}
	if err := l.tick(ctx); err != nil {
		return err
	}
	tx, err := l.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := do(tx, l.now(), head); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	l.kick()
	return l.reload(ctx)
}

// SaveCategory creates a category or changes one. It returns the category's id.
func (l *Ledger) SaveCategory(ctx context.Context, in CategoryInput) (id int, err error) {
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Name == "" || len([]rune(in.Name)) > 40:
		return 0, Invalid("分类名称要有 1 到 40 个字")
	case in.Period != "none" && in.Period != "day" && in.Period != "week" && in.Period != "month":
		return 0, Invalid("周期只能是 none、day、week、month")
	case in.Total < 0 || in.Hold < 0:
		return 0, Invalid("总额度和在途占用不能是负数")
	}
	for _, ch := range in.Channels {
		if ch <= 0 {
			return 0, Invalid("渠道编号要是正整数")
		}
	}
	if in.Period != "none" {
		in.Expires = nil
	}
	err = l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		for _, ch := range in.Channels {
			var other string
			err := tx.QueryRow(ctx, `SELECT c.name FROM quota.category_channel cc JOIN quota.category c ON c.id = cc.category_id
				WHERE cc.channel_id = $1 AND cc.category_id <> $2`, ch, in.ID).Scan(&other)
			if err == nil {
				return Invalid(fmt.Sprintf("渠道 #%d 已经在分类「%s」里", ch, other))
			} else if !isNoRows(err) {
				return err
			}
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM quota.category WHERE name = $1 AND id <> $2 AND closed_at IS NULL)`,
			in.Name, in.ID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return Invalid(fmt.Sprintf("已经有名为「%s」的分类", in.Name))
		}
		if in.ID == 0 {
			anchor := startOfDay(now, l.opt.Location)
			if in.Anchor != nil {
				anchor = *in.Anchor
			}
			if err := tx.QueryRow(ctx, `INSERT INTO quota.category (name, period, anchor, carry, expires, total, hold)
				VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
				in.Name, in.Period, anchor, in.Carry, in.Expires, in.Total, in.Hold).Scan(&id); err != nil {
				return err
			}
		} else {
			id = in.ID
			old := l.cats[id]
			if old == nil {
				return Invalid("这个分类不存在")
			}
			var granted int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(share), 0) FROM quota.account WHERE category_id = $1 AND closed_at IS NULL`, id).Scan(&granted); err != nil {
				return err
			}
			if in.Total > 0 && granted > in.Total {
				return Invalid("总额度不能小于已经分给成员的份额之和")
			}
			anchor := old.Anchor
			if in.Anchor != nil {
				anchor = *in.Anchor
			}
			if _, err := tx.Exec(ctx, `UPDATE quota.category SET name = $1, period = $2, anchor = $3, carry = $4, expires = $5, total = $6, hold = $7
				WHERE id = $8`, in.Name, in.Period, anchor, in.Carry, in.Expires, in.Total, in.Hold, id); err != nil {
				return err
			}
			// A new calendar takes effect from the period that contains now: nothing is granted or ended for the change itself.
			if in.Period != old.Period || !anchor.Equal(old.Anchor) || !sameTime(in.Expires, old.Expires) {
				no := 0
				if in.Period != "none" {
					no = periodAt(anchor, in.Period, now, l.opt.Location)
				} else if in.Expires != nil && !now.Before(*in.Expires) {
					no = 1
				}
				if _, err := tx.Exec(ctx, `UPDATE quota.account SET period_no = $1 WHERE category_id = $2 AND closed_at IS NULL`, no, id); err != nil {
					return err
				}
			}
		}
		// A channel that stays keeps the row it joined at; one that joins now counts from the rows after head.
		keep := make([]int32, len(in.Channels))
		for i, ch := range in.Channels {
			keep[i] = int32(ch)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM quota.category_channel WHERE category_id = $1 AND NOT (channel_id = ANY($2))`, id, keep); err != nil {
			return err
		}
		for _, ch := range in.Channels {
			if _, err := tx.Exec(ctx, `INSERT INTO quota.category_channel (channel_id, category_id, since_log_id) VALUES ($1, $2, $3)
				ON CONFLICT (channel_id) DO NOTHING`, ch, id, head); err != nil {
				return err
			}
		}
		return nil
	})
	return id, err
}

// CloseCategory removes a category that no member holds a share of. Its history stays.
func (l *Ledger) CloseCategory(ctx context.Context, id int) error {
	return l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM quota.account WHERE category_id = $1 AND closed_at IS NULL`, id).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return Invalid(fmt.Sprintf("还有 %d 个成员持有这个分类的份额，先移除他们", open))
		}
		if _, err := tx.Exec(ctx, `DELETE FROM quota.category_channel WHERE category_id = $1`, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE quota.category SET closed_at = $1 WHERE id = $2 AND closed_at IS NULL`, now, id)
		if err == nil && tag.RowsAffected() == 0 {
			return Invalid("这个分类不存在")
		}
		return err
	})
}

type AccountInput struct {
	CategoryID int    `json:"category_id"`
	UserID     int    `json:"user_id"`
	Share      int64  `json:"share"`
	Opening    *int64 `json:"opening"` // first balance; nil: the share
	// InWallet says the member's New API wallet already holds the opening balance (a balance taken over
	// from the wallet), so the wallet is left as it is.
	InWallet bool `json:"in_wallet"`
}

// OpenAccount gives a member a share of a category.
func (l *Ledger) OpenAccount(ctx context.Context, in AccountInput, actor int) (id int64, err error) {
	ids, err := l.OpenAccounts(ctx, []AccountInput{in}, actor)
	if err != nil {
		return 0, err
	}
	return ids[0], nil
}

// OpenAccounts gives several members a share each, all of them or none: a whole user group in one
// step. When one of several is refused, the refusal names that member.
func (l *Ledger) OpenAccounts(ctx context.Context, ins []AccountInput, actor int) (ids []int64, err error) {
	if len(ins) == 0 {
		return nil, Invalid("请选择成员")
	}
	for _, in := range ins {
		if in.Share < 0 {
			return nil, Invalid("份额不能是负数")
		}
	}
	err = l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		ids = ids[:0]
		// The total is checked for everything asked for at once, so the refusal states the whole sum.
		asked := map[int]int64{}
		for _, in := range ins {
			asked[in.CategoryID] += in.Share
		}
		for category, sum := range asked {
			cat := l.cats[category]
			if cat == nil {
				return Invalid("这个分类不存在")
			}
			if err := l.room(ctx, tx, cat, sum); err != nil {
				return err
			}
		}
		for _, in := range ins {
			id, err := l.open(ctx, tx, now, head, in, actor)
			var refused Invalid
			if len(ins) > 1 && errors.As(err, &refused) {
				return Invalid(fmt.Sprintf("用户 #%d：%s", in.UserID, refused))
			}
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	return ids, err
}

// open adds one share inside an administrator action. The category's total has been checked.
func (l *Ledger) open(ctx context.Context, tx pgx.Tx, now time.Time, head int64, in AccountInput, actor int) (int64, error) {
	cat := l.cats[in.CategoryID]
	if a, err := l.account(ctx, tx, cat.ID, in.UserID); err != nil {
		return 0, err
	} else if a != nil {
		return 0, Invalid("这个成员已经有这个分类的份额")
	}
	a := &Account{CategoryID: cat.ID, UserID: in.UserID, Share: in.Share}
	if cat.Period != "none" {
		a.PeriodNo = periodAt(cat.Anchor, cat.Period, now, l.opt.Location)
	} else if cat.Expires != nil && !now.Before(*cat.Expires) {
		return 0, Invalid("这个分类已经到期")
	}
	a.Since = head // what the member used up to here was used without this share (see book)
	if err := tx.QueryRow(ctx, `INSERT INTO quota.account (category_id, user_id, share, period_no, since_log_id) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		a.CategoryID, a.UserID, a.Share, a.PeriodNo, a.Since).Scan(&a.ID); err != nil {
		return 0, err
	}
	opening := in.Share
	if in.Opening != nil {
		opening = *in.Opening
	}
	note := ""
	if in.InWallet {
		note = "钱包里已有这笔余额"
	}
	_, err := l.post(ctx, tx, a, entry{kind: "opening", amount: opening, at: now, note: note, actor: &actor, mirror: !in.InWallet})
	return a.ID, err
}

// room refuses a share that would take the category past its total.
func (l *Ledger) room(ctx context.Context, tx pgx.Tx, cat *Category, more int64) error {
	if cat.Total == 0 || more <= 0 {
		return nil
	}
	var granted int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(share), 0) FROM quota.account WHERE category_id = $1 AND closed_at IS NULL`, cat.ID).Scan(&granted); err != nil {
		return err
	}
	if granted+more > cat.Total {
		return Invalid(fmt.Sprintf("「%s」的总额度不够：已分出 %s，还想分 %s，总额度只有 %s", cat.Name, l.usd(granted), l.usd(more), l.usd(cat.Total)))
	}
	return nil
}

func (l *Ledger) openAccount(ctx context.Context, tx pgx.Tx, id int64) (*Account, *Category, error) {
	a := &Account{}
	err := tx.QueryRow(ctx, `SELECT id, category_id, user_id, share, balance, period_no, created_at FROM quota.account
		WHERE id = $1 AND closed_at IS NULL FOR UPDATE`, id).Scan(&a.ID, &a.CategoryID, &a.UserID, &a.Share, &a.Balance, &a.PeriodNo, &a.CreatedAt)
	if isNoRows(err) {
		return nil, nil, Invalid("这个份额不存在或已移除")
	}
	if err != nil {
		return nil, nil, err
	}
	cat := l.cats[a.CategoryID]
	if cat == nil {
		return nil, nil, Invalid("这个分类不存在")
	}
	return a, cat, nil
}

// SetShare changes what a member gets per period. The difference takes effect at once.
func (l *Ledger) SetShare(ctx context.Context, accountID, share int64, actor int) error {
	if share < 0 {
		return Invalid("份额不能是负数")
	}
	return l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		a, cat, err := l.openAccount(ctx, tx, accountID)
		if err != nil {
			return err
		}
		delta := share - a.Share
		if delta == 0 {
			return nil
		}
		if err := l.room(ctx, tx, cat, delta); err != nil {
			return err
		}
		note := fmt.Sprintf("份额 %s → %s", l.usd(a.Share), l.usd(share))
		a.Share = share
		_, err = l.post(ctx, tx, a, entry{kind: "adjust", amount: delta, at: now, note: note, actor: &actor, mirror: true})
		return err
	})
}

// Adjust adds to a balance or takes from it, once.
func (l *Ledger) Adjust(ctx context.Context, accountID, amount int64, note string, actor int) error {
	if amount == 0 {
		return Invalid("调整的数不能是 0")
	}
	return l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		a, _, err := l.openAccount(ctx, tx, accountID)
		if err != nil {
			return err
		}
		_, err = l.post(ctx, tx, a, entry{kind: "adjust", amount: amount, at: now, note: strings.TrimSpace(note), actor: &actor, mirror: true})
		return err
	})
}

// CloseAccount takes a member's share away: what is left of the balance leaves his wallet too.
func (l *Ledger) CloseAccount(ctx context.Context, accountID int64, actor int) error {
	return l.change(ctx, func(tx pgx.Tx, now time.Time, head int64) error {
		a, _, err := l.openAccount(ctx, tx, accountID)
		if err != nil {
			return err
		}
		if a.Balance != 0 {
			if _, err := l.post(ctx, tx, a, entry{kind: "reset", amount: -a.Balance, at: now, note: "移除份额", actor: &actor, mirror: true}); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE quota.account SET closed_at = $1 WHERE id = $2`, now, a.ID)
		return err
	})
}

// usd writes quota units as dollars, for messages and notes people read.
func (l *Ledger) usd(units int64) string {
	return "$" + strconv.FormatFloat(float64(units)/l.opt.Unit, 'f', -1, 64)
}

func startOfDay(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
