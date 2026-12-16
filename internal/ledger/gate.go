package ledger

import (
	"context"
	"fmt"
	"time"
)

// CheckRequest is what the gate plugin knows when it asks.
type CheckRequest struct {
	User    int
	Channel int    // 0 before New API has chosen a channel
	Group   string // the request's group
	Model   string
	Stage   string // ingress or egress
	Attempt int    // 0 for the first channel New API tries
}

type Verdict struct {
	Allow     bool   `json:"allow"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message,omitempty"`
	Category  string `json:"category,omitempty"`
	Remaining *int64 `json:"remaining,omitempty"` // balance less the holds of requests in flight
}

var pass = Verdict{Allow: true}

// Check says whether the request may go on. An error means the ledger cannot tell; the plugin then
// refuses the request unless it is configured to let it through.
func (l *Ledger) Check(ctx context.Context, q CheckRequest) (Verdict, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.tick(ctx); err != nil {
		return Verdict{}, err
	}
	if q.Channel != 0 {
		cat := l.byChannel[q.Channel]
		if cat == nil {
			return pass, nil // a channel outside every category is not this ledger's business
		}
		// The request holds its amount from the moment New API is about to send it. A retry on another
		// channel is the same request and keeps the hold of its first attempt.
		return l.verdict(ctx, cat, q.User, q.Stage == "egress" && q.Attempt == 0)
	}
	// No channel yet: refuse only when every channel New API could choose is in a category the member cannot use.
	channels, err := l.candidates(ctx, q.Group, q.Model)
	if err != nil {
		return Verdict{}, err
	}
	var refused *Verdict
	seen := map[int]bool{}
	for _, ch := range channels {
		cat := l.byChannel[ch]
		if cat == nil {
			return pass, nil
		}
		if seen[cat.ID] {
			continue
		}
		seen[cat.ID] = true
		v, err := l.verdict(ctx, cat, q.User, false)
		if err != nil {
			return Verdict{}, err
		}
		if v.Allow {
			return v, nil
		}
		if refused == nil {
			refused = &v
		}
	}
	if refused != nil {
		return *refused, nil
	}
	return pass, nil // unknown group or model here (the auto group, for one): the check with the channel decides
}

func (l *Ledger) verdict(ctx context.Context, cat *Category, user int, take bool) (Verdict, error) {
	v := Verdict{Category: cat.Name}
	var balance int64
	var periodNo int
	err := l.db.QueryRow(ctx, `SELECT balance, period_no FROM quota.account
		WHERE category_id = $1 AND user_id = $2 AND closed_at IS NULL`, cat.ID, user).Scan(&balance, &periodNo)
	if err != nil {
		if isNoRows(err) {
			v.Code, v.Message = "quota.not_granted", fmt.Sprintf("你没有「%s」分类的额度", cat.Name)
			return v, nil
		}
		return v, err
	}
	now := l.now()
	if cat.Period == "none" && cat.Expires != nil && !now.Before(*cat.Expires) {
		v.Code, v.Message = "quota.expired", fmt.Sprintf("「%s」分类的额度已到期", cat.Name)
		return v, nil
	}
	hold, err := l.holdSize(ctx, cat)
	if err != nil {
		return v, err
	}
	key := holdKey{user, cat.ID}
	live := l.holds[key][:0]
	for _, until := range l.holds[key] {
		if until.After(now) {
			live = append(live, until)
		}
	}
	l.holds[key] = live
	left := balance - hold*int64(len(live))
	v.Remaining = &left
	if left <= 0 {
		if balance > 0 {
			v.Code, v.Message = "quota.busy", fmt.Sprintf("「%s」分类的余额正被进行中的请求占用，请稍后再试", cat.Name)
		} else {
			v.Code, v.Message = "quota.exhausted", fmt.Sprintf("「%s」分类的额度已用完", cat.Name)
		}
		return v, nil
	}
	if take && hold > 0 {
		l.holds[key] = append(live, now.Add(l.opt.HoldTTL))
	}
	v.Allow = true
	return v, nil
}

type holdKey struct{ user, category int }

type cachedHold struct {
	size  int64
	until time.Time
}

// holdSize is how much of a balance one request in flight keeps back. Unless the category sets it,
// it is the dearest of the category's last 50 requests: what the next one may plausibly cost.
func (l *Ledger) holdSize(ctx context.Context, cat *Category) (int64, error) {
	if cat.Hold > 0 {
		return cat.Hold, nil
	}
	now := l.now()
	if c, ok := l.autoHold[cat.ID]; ok && now.Before(c.until) {
		return c.size, nil
	}
	var size int64
	err := l.db.QueryRow(ctx, `SELECT COALESCE(max(-amount), 0) FROM (
		SELECT e.amount FROM quota.entry e JOIN quota.account a ON a.id = e.account_id
		WHERE a.category_id = $1 AND e.kind = 'usage' ORDER BY e.id DESC LIMIT 50) t`, cat.ID).Scan(&size)
	if err != nil {
		return 0, err
	}
	size = max(size, l.opt.HoldFloor)
	l.autoHold[cat.ID] = cachedHold{size, now.Add(time.Minute)}
	return size, nil
}

// release frees one hold of a request that has ended. The report hook and the log row both say so
// for a billed request; the request id makes it count once.
func (l *Ledger) release(user, category int, requestID string) {
	if requestID != "" && !l.ended.add(requestID) {
		return
	}
	key := holdKey{user, category}
	if h := l.holds[key]; len(h) > 0 {
		l.holds[key] = h[1:]
	}
}

// Report is what the plugin sends after New API has settled a request.
type Report struct {
	User      int    `json:"user"`
	Channel   int    `json:"channel"`
	RequestID string `json:"requestId"`
	Quota     int64  `json:"quota"`   // what New API charged; 0 for a failed request
	Refused   bool   `json:"refused"` // the gate itself turned the request away: it held nothing
}

// Report frees the hold of a finished request. It is only a faster signal: amounts come from the logs,
// and a report that never arrives costs nothing but the hold's lifetime.
func (l *Ledger) Report(ctx context.Context, r Report) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	cat := l.byChannel[r.Channel]
	if cat == nil || r.Refused {
		return nil
	}
	if r.Quota == 0 {
		// Nothing was charged, so no log row will come to free the hold (New API writes error rows only on request).
		l.release(r.User, cat.ID, r.RequestID)
		return nil
	}
	// A charged request frees its hold when its log row is booked, so the balance never shows both or neither.
	return l.tick(ctx)
}

type cachedRoutes struct {
	channels []int
	until    time.Time
}

// candidates lists the channels New API may choose for a group and model.
func (l *Ledger) candidates(ctx context.Context, group, model string) ([]int, error) {
	key := group + "\x00" + model
	now := l.now()
	if c, ok := l.routes[key]; ok && now.Before(c.until) {
		return c.channels, nil
	}
	rows, err := l.src.Query(ctx, `SELECT channel_id FROM abilities WHERE "group" = $1 AND model = $2 AND enabled`, group, model)
	if err != nil {
		return nil, fmt.Errorf("read New API abilities: %w", err)
	}
	defer rows.Close()
	var channels []int
	for rows.Next() {
		var ch int
		if err := rows.Scan(&ch); err != nil {
			return nil, err
		}
		channels = append(channels, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(l.routes) > 5000 {
		l.routes = map[string]cachedRoutes{}
	}
	l.routes[key] = cachedRoutes{channels, now.Add(15 * time.Second)}
	return channels, nil
}
