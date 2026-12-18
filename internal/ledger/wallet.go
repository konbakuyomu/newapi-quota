package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"
)

// The member's New API wallet is the backstop under the gate: it holds the sum of his balances,
// so that with the gate switched off he can still spend no more than he was given in total.
//
// New API takes usage from the wallet by itself. Everything else that moves a balance (a grant,
// a period reset, an administrator's change) is mirrored here as one change of the wallet through
// New API's own administrator API. The ledger never writes New API's tables.

// Adjuster changes a wallet in New API.
type Adjuster interface {
	// AdjustWallet adds delta, which may be negative, to the user's wallet. A *Rejected error means
	// New API refused and nothing changed; an *Unauthorized error means New API turned away the
	// service's token before it looked at the change, so nothing changed either; any other error
	// leaves the outcome unknown.
	AdjustWallet(ctx context.Context, user int, delta int64) error
}

// Rejected is New API's refusal of a wallet change.
type Rejected struct{ Message string }

func (r *Rejected) Error() string { return "New API refused: " + r.Message }

// Unauthorized is New API turning away the service's own access token: it expired, was revoked,
// lost a scope or belongs to someone who may not manage users. The change itself was not looked
// at, so it waits until the token is replaced.
type Unauthorized struct{ Message string }

func (u *Unauthorized) Error() string {
	return "New API does not accept the service's access token: " + u.Message
}

// retryToken is how long wallet changes wait after New API turned the service's token away.
const retryToken = 30 * time.Second

type WalletOp struct {
	ID        int64     `json:"id"`
	UserID    int       `json:"user_id"`
	Amount    int64     `json:"amount"`
	State     string    `json:"state"`
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"created_at"`
}

func (l *Ledger) walletOps(ctx context.Context) ([]WalletOp, error) {
	rows, err := l.db.Query(ctx, `SELECT id, user_id, amount, state, error, created_at FROM quota.wallet_op
		WHERE state <> 'done' ORDER BY id LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WalletOp{}
	for rows.Next() {
		var op WalletOp
		if err := rows.Scan(&op.ID, &op.UserID, &op.Amount, &op.State, &op.Error, &op.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, rows.Err()
}

// unsure is how long a change with an unknown outcome is left alone before the ledger looks for it in
// New API's logs. New API must have finished or given up on the request by then.
const unsure = 60 * time.Second

// RunWallet pushes wallet changes until ctx ends. adminID is the New API user the service acts as.
func (l *Ledger) RunWallet(ctx context.Context, api Adjuster, adminID int) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		err := l.PushWallet(ctx, api, adminID)
		var unauthorized *Unauthorized
		if errors.As(err, &unauthorized) {
			// Every other change would be turned away the same way: wait for a new token.
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryToken):
			}
			continue
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("wallet: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		case <-ticker.C:
		}
	}
}

// PushWallet sends the waiting changes to New API, one per member.
func (l *Ledger) PushWallet(ctx context.Context, api Adjuster, adminID int) error {
	if err := l.settleUnsure(ctx, adminID); err != nil {
		return err
	}
	// A member with a change of unknown outcome waits: sending the next one first could hide a double.
	rows, err := l.db.Query(ctx, `SELECT DISTINCT user_id FROM quota.wallet_op p WHERE state = 'pending'
		AND NOT EXISTS (SELECT 1 FROM quota.wallet_op s WHERE s.user_id = p.user_id AND s.state = 'sending') ORDER BY user_id`)
	if err != nil {
		return err
	}
	var users []int
	for rows.Next() {
		var u int
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		users = append(users, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, user := range users {
		if err := l.pushOne(ctx, api, user); err != nil {
			return err
		}
	}
	return nil
}

func (l *Ledger) pushOne(ctx context.Context, api Adjuster, user int) error {
	// All of the member's waiting changes go as one: a period reset and the grant after it become a single difference.
	var batch, sum int64
	err := l.db.QueryRow(ctx, `WITH sent AS (
			UPDATE quota.wallet_op SET state = 'sending', sent_at = now(), log_floor = $2,
				batch = (SELECT min(id) FROM quota.wallet_op WHERE user_id = $1 AND state = 'pending')
			WHERE user_id = $1 AND state = 'pending' RETURNING batch, amount)
		SELECT COALESCE(min(batch), 0), COALESCE(sum(amount), 0) FROM sent`, user, l.maxLogID(ctx)).Scan(&batch, &sum)
	if err != nil || batch == 0 {
		return err
	}
	if sum != 0 {
		err = api.AdjustWallet(ctx, user, sum)
		var rejected *Rejected
		var unauthorized *Unauthorized
		switch {
		case errors.As(err, &unauthorized):
			// Nothing changed: the changes wait, unsent, until New API takes the service's token again.
			if _, dbErr := l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'pending', batch = NULL, sent_at = NULL, log_floor = NULL
				WHERE batch = $1 AND state = 'sending'`, batch); dbErr != nil {
				return dbErr
			}
			return err
		case errors.As(err, &rejected):
			log.Printf("wallet: user %d, change %+d: %v", user, sum, err)
			_, err = l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'failed', error = $1 WHERE batch = $2 AND state = 'sending'`, rejected.Message, batch)
			return err
		case err != nil:
			log.Printf("wallet: user %d, change %+d: outcome unknown, will look for it in New API's logs: %v", user, sum, err)
			return nil
		}
	}
	_, err = l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'done', done_at = now(), error = '' WHERE batch = $1 AND state = 'sending'`, batch)
	return err
}

// settleUnsure decides the changes whose outcome was unknown: New API writes a log row for every
// wallet change an administrator makes, so the row tells whether the change went through.
func (l *Ledger) settleUnsure(ctx context.Context, adminID int) error {
	rows, err := l.db.Query(ctx, `SELECT batch, user_id, sum(amount), min(log_floor) FROM quota.wallet_op
		WHERE state = 'sending' AND sent_at < now() - make_interval(secs => $1) GROUP BY batch, user_id`, unsure.Seconds())
	if err != nil {
		return err
	}
	type group struct {
		batch, sum, floor int64
		user              int
	}
	var groups []group
	for rows.Next() {
		var g group
		if err := rows.Scan(&g.batch, &g.user, &g.sum, &g.floor); err != nil {
			rows.Close()
			return err
		}
		groups = append(groups, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, g := range groups {
		done, err := l.applied(ctx, g.user, g.sum, g.floor, adminID)
		if err != nil {
			return err
		}
		if done {
			_, err = l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'done', done_at = now() WHERE batch = $1 AND state = 'sending'`, g.batch)
		} else {
			_, err = l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'pending', batch = NULL WHERE batch = $1 AND state = 'sending'`, g.batch)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// applied looks in New API's logs for the row of a wallet change made by adminID after log id floor.
func (l *Ledger) applied(ctx context.Context, user int, delta, floor int64, adminID int) (bool, error) {
	action, amount := "user.quota_add", delta
	if delta < 0 {
		action, amount = "user.quota_subtract", -delta
	}
	rows, err := l.src.Query(ctx, `SELECT other FROM logs WHERE id > $1 AND user_id = $2 AND other LIKE '%user.quota_%' ORDER BY id LIMIT 500`, floor, user)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var other string
		if err := rows.Scan(&other); err != nil {
			return false, err
		}
		var doc struct {
			Op struct {
				Action string `json:"action"`
				Params struct {
					Requested int64 `json:"requested_quota"`
				} `json:"params"`
			} `json:"op"`
			Admin struct {
				ID int `json:"admin_id"`
			} `json:"admin_info"`
		}
		if json.Unmarshal([]byte(other), &doc) == nil && doc.Op.Action == action && doc.Op.Params.Requested == amount && doc.Admin.ID == adminID {
			return true, nil
		}
	}
	return false, rows.Err()
}

// DropWallet gives a failed change up: the wallet stays as it is (the member was deleted in New API,
// say). The row is kept, marked with who dropped it.
func (l *Ledger) DropWallet(ctx context.Context, id int64, actor int) error {
	tag, err := l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'done', done_at = now(), error = error || $2
		WHERE id = $1 AND state = 'failed'`, id, fmt.Sprintf(" (given up by user %d)", actor))
	if err == nil && tag.RowsAffected() == 0 {
		return Invalid("这条钱包变更不在失败状态")
	}
	return err
}

// RetryWallet puts a failed change back in the queue.
func (l *Ledger) RetryWallet(ctx context.Context, id int64) error {
	tag, err := l.db.Exec(ctx, `UPDATE quota.wallet_op SET state = 'pending', batch = NULL, error = '' WHERE id = $1 AND state = 'failed'`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return Invalid("这条钱包变更不在失败状态")
	}
	l.kick()
	return err
}
