package ledger

// These tests run against a real PostgreSQL, with a stand-in for New API's tables.
//
//	QUOTA_TEST_DATABASE_URL=postgres://user:pass@127.0.0.1/quota_test go test ./internal/ledger/
//
// The database's name must end in _test: every test rebuilds its schema quota and the stand-in tables.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const standIn = `
DROP SCHEMA IF EXISTS quota CASCADE;
DROP TABLE IF EXISTS logs, abilities, channels, users;
CREATE TABLE logs (id bigserial PRIMARY KEY, user_id integer, created_at bigint, type integer, quota integer DEFAULT 0,
	channel_id integer, model_name text DEFAULT '', request_id text DEFAULT '', other text DEFAULT '');
CREATE TABLE abilities ("group" text, model text, channel_id integer, enabled boolean);
CREATE TABLE channels (id integer PRIMARY KEY, name text, status integer, "group" text, models text);
CREATE TABLE users (id integer PRIMARY KEY, username text, display_name text, "group" text, role integer, status integer, quota bigint);
`

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) forward(d time.Duration) { c.t = c.t.Add(d) }

var shanghai = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(err)
	}
	return loc
}()

type bench struct {
	*testing.T
	l   *Ledger
	db  *pgxpool.Pool
	c   *clock
	ctx context.Context
}

func pool(t *testing.T) *pgxpool.Pool {
	dsn := os.Getenv("QUOTA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("QUOTA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var name string
	if err := db.QueryRow(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, "_test") {
		t.Fatalf("refusing to rebuild database %q: its name does not end in _test", name)
	}
	if _, err := db.Exec(ctx, standIn); err != nil {
		t.Fatal(err)
	}
	return db
}

// start opens a ledger on empty tables at 10:00 on 16 December 2026, Shanghai time.
func start(t *testing.T) *bench {
	db := pool(t)
	c := &clock{time.Date(2026, 12, 16, 10, 0, 0, 0, shanghai)}
	l, err := Open(context.Background(), db, db, Options{Location: shanghai, HoldFloor: 10})
	if err != nil {
		t.Fatal(err)
	}
	l.now = c.now
	return &bench{t, l, db, c, context.Background()}
}

func (b *bench) category(in CategoryInput) int {
	b.Helper()
	if in.Period == "" {
		in.Period = "none"
	}
	id, err := b.l.SaveCategory(b.ctx, in)
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (b *bench) account(category, user int, share int64) int64 {
	b.Helper()
	id, err := b.l.OpenAccount(b.ctx, AccountInput{CategoryID: category, UserID: user, Share: share}, 1)
	if err != nil {
		b.Fatal(err)
	}
	return id
}

// log writes a New API log row at the clock's time and returns its id.
func (b *bench) log(kind, user, channel int, quota int64, requestID string) int64 {
	b.Helper()
	var id int64
	err := b.db.QueryRow(b.ctx, `INSERT INTO logs (user_id, created_at, type, quota, channel_id, model_name, request_id)
		VALUES ($1, $2, $3, $4, $5, 'm', $6) RETURNING id`, user, b.c.t.Unix(), kind, quota, channel, requestID).Scan(&id)
	if err != nil {
		b.Fatal(err)
	}
	return id
}

func (b *bench) use(user, channel int, quota int64) int64 {
	b.Helper()
	return b.log(logConsume, user, channel, quota, "")
}

func (b *bench) tick() {
	b.Helper()
	if err := b.l.Tick(b.ctx); err != nil {
		b.Fatal(err)
	}
}

func (b *bench) balance(account int64) int64 {
	b.Helper()
	var v int64
	if err := b.db.QueryRow(b.ctx, `SELECT balance FROM quota.account WHERE id = $1`, account).Scan(&v); err != nil {
		b.Fatal(err)
	}
	return v
}

// entries lists an account's journal as "kind amount".
func (b *bench) entries(account int64) string {
	b.Helper()
	return b.list(`SELECT kind || ' ' || amount FROM quota.entry WHERE account_id = $1 ORDER BY id`, account)
}

// ops lists a user's wallet changes as "amount state".
func (b *bench) ops(user int) string {
	b.Helper()
	return b.list(`SELECT amount || ' ' || state FROM quota.wallet_op WHERE user_id = $1 ORDER BY id`, user)
}

func (b *bench) list(sql string, args ...any) string {
	b.Helper()
	rows, err := b.db.Query(b.ctx, sql, args...)
	if err != nil {
		b.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			b.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func (b *bench) number(sql string, args ...any) int64 {
	b.Helper()
	var v int64
	if err := b.db.QueryRow(b.ctx, sql, args...).Scan(&v); err != nil {
		b.Fatal(err)
	}
	return v
}

func (b *bench) check(user, channel int, stage string) Verdict {
	b.Helper()
	v, err := b.l.Check(b.ctx, CheckRequest{User: user, Channel: channel, Stage: stage, Group: "default", Model: "m"})
	if err != nil {
		b.Fatal(err)
	}
	return v
}

func same[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func invalid(t *testing.T, what string, err error) {
	t.Helper()
	var inv Invalid
	if !errors.As(err, &inv) {
		t.Errorf("%s: got %v, want a refusal the administrator can read", what, err)
	}
}

func TestUsageComesFromTheLogsAndCountsOnce(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17, 18}})
	acc := b.account(cat, 5, 1_000_000)

	b.use(5, 17, 150_000)               // counted
	b.use(5, 18, 50_000)                // the category's other channel
	b.use(5, 99, 70_000)                // a channel outside every category
	b.use(6, 17, 40_000)                // a user without a share
	b.log(logRefund, 5, 17, 20_000, "") // New API gave some back
	b.log(5, 5, 17, 999_999, "")        // an error row: not a charge
	b.log(1, 5, 17, 999_999, "")        // a top-up row: not a charge
	b.tick()
	b.c.forward(2 * time.Second)
	b.tick() // reads the last rows again; nothing may count twice

	same(t, "balance", b.balance(acc), 1_000_000-150_000-50_000+20_000)
	same(t, "entries", b.entries(acc), "opening 1000000, usage -150000, usage -50000, refund 20000")
	same(t, "stray", b.list(`SELECT user_id || ' ' || amount FROM quota.stray`), "6 40000")
}

func TestHistoryBeforeTheFirstStartIsNotBilled(t *testing.T) {
	db := pool(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO logs (user_id, created_at, type, quota, channel_id) VALUES (5, 1, 2, 300000, 17)`); err != nil {
		t.Fatal(err)
	}
	l, err := Open(ctx, db, db, Options{Location: shanghai})
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{time.Now()}
	l.now = c.now
	b := &bench{t, l, db, c, ctx}
	cat := b.category(CategoryInput{Name: "GPT", Channels: []int{17}})
	acc := b.account(cat, 5, 1_000_000)
	b.c.forward(2 * time.Second) // the last rows are read again from here on
	b.tick()
	same(t, "balance", b.balance(acc), 1_000_000)
	same(t, "entries", b.entries(acc), "opening 1000000")
	same(t, "stray", b.number(`SELECT count(*) FROM quota.stray`), 0)
}

// What a member used before he had a share, or before the channel was in a category, was paid from his
// wallet as it then was. The share he is given later starts whole: a balance taken over from the wallet
// would otherwise be charged twice.
func TestUseBeforeAShareIsNotChargedToIt(t *testing.T) {
	b := start(t)
	b.use(5, 17, 111) // no category has the channel yet
	b.tick()
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "before the channel was in a category: stray", b.number(`SELECT count(*) FROM quota.stray`), 0)

	b.use(5, 17, 222) // the category has the channel, the member has no share
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "without a share: stray", b.list(`SELECT user_id || ' ' || amount FROM quota.stray`), "5 222")

	late := b.use(5, 17, 333) // made before the share, read only after it
	if _, err := b.db.Exec(b.ctx, `UPDATE logs SET type = 0 WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}
	acc := b.account(cat, 5, 1000)
	if _, err := b.db.Exec(b.ctx, `UPDATE logs SET type = 2 WHERE id = $1`, late); err != nil {
		t.Fatal(err)
	}
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "balance right after the share", b.balance(acc), 1000)
	same(t, "made before the share: stray", b.list(`SELECT user_id || ' ' || amount FROM quota.stray ORDER BY log_id`), "5 222, 5 333")

	b.use(5, 17, 100)
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "balance after use", b.balance(acc), 900)
	same(t, "entries", b.entries(acc), "opening 1000, usage -100")

	// A channel that joins the category later: only what follows counts.
	b.use(5, 18, 444)
	b.tick()
	b.category(CategoryInput{ID: cat, Name: "DeepSeek", Channels: []int{17, 18}})
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "balance after the channel joined", b.balance(acc), 900)
	b.use(5, 18, 50)
	b.use(5, 17, 50) // the channel that was there all along keeps counting
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "balance after use on both channels", b.balance(acc), 800)

	// A channel that leaves counts no more; in another category it starts from there.
	b.category(CategoryInput{ID: cat, Name: "DeepSeek", Channels: []int{17}})
	b.use(5, 18, 70)
	b.tick()
	other := b.category(CategoryInput{Name: "Other", Channels: []int{18}})
	acc2 := b.account(other, 5, 500)
	b.use(5, 18, 20)
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "the first category after the channel left", b.balance(acc), 800)
	same(t, "the second category", b.balance(acc2), 480)
	same(t, "stray at the end", b.number(`SELECT count(*) FROM quota.stray`), 2)
}

func TestARowCommittedLateIsStillBooked(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	acc := b.account(cat, 5, 1000)
	insert := func(id int64, quota int) {
		if _, err := b.db.Exec(b.ctx, `INSERT INTO logs (id, user_id, created_at, type, quota, channel_id) VALUES ($1, 5, $2, 2, $3, 17)`,
			id, b.c.t.Unix(), quota); err != nil {
			t.Fatal(err)
		}
	}
	insert(3, 100)
	b.tick()
	same(t, "after the higher id", b.balance(acc), 900)
	insert(2, 30) // PostgreSQL may commit a lower id after a higher one
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "after the lower id", b.balance(acc), 870)
	b.c.forward(2 * time.Second)
	b.tick()
	same(t, "read again", b.balance(acc), 870)
}

func TestAPeriodStartsAgainOrCarriesOver(t *testing.T) {
	b := start(t)
	again := b.category(CategoryInput{Name: "每天重置", Channels: []int{1}, Period: "day"})
	carry := b.category(CategoryInput{Name: "每天结转", Channels: []int{2}, Period: "day", Carry: true})
	a, c := b.account(again, 5, 100), b.account(carry, 5, 100)

	b.use(5, 1, 30)
	b.use(5, 2, 30)
	b.tick()
	same(t, "day 0 reset", b.balance(a), 70)
	same(t, "day 0 carry", b.balance(c), 70)

	b.c.forward(24 * time.Hour) // 10:00 the next day
	b.tick()
	same(t, "day 1 reset: back to the share", b.balance(a), 100)
	same(t, "day 1 carry: the rest is kept", b.balance(c), 170)
	same(t, "reset entries", b.entries(a), "opening 100, usage -30, reset -70, grant 100")
	same(t, "carry entries", b.entries(c), "opening 100, usage -30, grant 100")

	// An overshoot: forgiven where the period starts again, owed where it carries over.
	b.use(5, 1, 130)
	b.use(5, 2, 200)
	b.tick()
	same(t, "overshoot reset", b.balance(a), -30)
	same(t, "overshoot carry", b.balance(c), -30)
	b.c.forward(24 * time.Hour)
	b.tick()
	same(t, "day 2 reset", b.balance(a), 100)
	same(t, "day 2 carry", b.balance(c), 70)

	// The service was down for three days; a request from the first of them is found in the logs.
	b.c.forward(20 * time.Hour) // day 3, 06:00
	b.use(5, 1, 20)
	b.use(5, 2, 20)
	b.c.forward(48 * time.Hour) // day 5
	b.tick()
	same(t, "day 5 reset", b.balance(a), 100)
	same(t, "day 5 carry", b.balance(c), 70+100-20+100+100)

	// The wallet moves with the balances: all its changes, less what New API took for usage, is their sum.
	changes := b.number(`SELECT sum(amount) FROM quota.wallet_op WHERE user_id = 5`)
	usage := b.number(`SELECT -sum(amount) FROM quota.entry WHERE kind = 'usage'`)
	same(t, "wallet", changes-usage, b.balance(a)+b.balance(c))

	view, err := b.l.Overview(b.ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "used this period", view.Categories[0].Accounts[0].Used, 0)
}

func TestAMonthlyShareIsGrantedOnTheSameDayEachMonth(t *testing.T) {
	b := start(t)
	anchor := time.Date(2026, 12, 2, 0, 0, 0, 0, shanghai)
	cat := b.category(CategoryInput{Name: "GPT", Channels: []int{30}, Period: "month", Anchor: &anchor})
	acc := b.account(cat, 11, 15_700_000) // opened in the middle of period 0
	b.use(11, 30, 700_000)
	b.c.t = time.Date(2027, 1, 1, 23, 59, 0, 0, shanghai)
	b.tick()
	same(t, "the day before", b.balance(acc), 15_000_000)
	b.c.t = time.Date(2027, 1, 2, 0, 0, 1, 0, shanghai)
	b.tick()
	same(t, "on the day", b.balance(acc), 15_700_000)
	b.c.t = time.Date(2027, 3, 2, 0, 0, 1, 0, shanghai)
	b.tick()
	same(t, "two periods later", b.entries(acc), "opening 15700000, usage -700000, reset -15000000, grant 15700000, reset -15700000, grant 15700000, reset -15700000, grant 15700000")
}

// One member, three categories, three calendars: a share that is never granted again, one every seven
// days, one every month. None of them moves another.
func TestEachCategoryKeepsItsOwnCalendar(t *testing.T) {
	b := start(t) // Wednesday 2026-12-16, 10:00
	monday := time.Date(2026, 12, 14, 0, 0, 0, 0, shanghai)
	second := time.Date(2026, 12, 2, 0, 0, 0, 0, shanghai)
	once := b.account(b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}}), 5, 100)
	weekly := b.account(b.category(CategoryInput{Name: "GPT", Channels: []int{30}, Period: "week", Anchor: &monday}), 5, 100)
	monthly := b.account(b.category(CategoryInput{Name: "Gemini", Channels: []int{19}, Period: "month", Anchor: &second}), 5, 100)
	for _, channel := range []int{17, 30, 19} {
		b.use(5, channel, 40)
	}
	balances := func() string {
		b.tick()
		return fmt.Sprint(b.balance(once), b.balance(weekly), b.balance(monthly))
	}

	b.c.t = time.Date(2026, 12, 20, 23, 59, 0, 0, shanghai)
	same(t, "a minute before the seventh day ends", balances(), "60 60 60")
	b.c.t = time.Date(2026, 12, 21, 0, 0, 1, 0, shanghai)
	same(t, "seven days after its start: the weekly one only", balances(), "60 100 60")
	b.use(5, 30, 10)
	b.c.t = time.Date(2027, 1, 1, 23, 59, 0, 0, shanghai)
	same(t, "the weekly one again on the 28th; the monthly one not yet", balances(), "60 100 60")
	b.c.t = time.Date(2027, 1, 2, 0, 0, 1, 0, shanghai)
	same(t, "a month after its start: the monthly one", balances(), "60 100 100")
	same(t, "the one-time share was never touched", b.entries(once), "opening 100, usage -40")
	same(t, "the weekly share", b.entries(weekly), "opening 100, usage -40, reset -60, grant 100, usage -10, reset -90, grant 100")
	same(t, "the monthly share", b.entries(monthly), "opening 100, usage -40, reset -60, grant 100")
}

func TestAOneTimeShareEndsAtItsExpiry(t *testing.T) {
	b := start(t)
	end := b.c.t.Add(time.Hour)
	cat := b.category(CategoryInput{Name: "Gemini", Channels: []int{19}, Expires: &end})
	acc := b.account(cat, 5, 100)
	b.use(5, 19, 40)
	same(t, "before", b.check(5, 19, "ingress").Allow, true)

	b.c.forward(2 * time.Hour)
	v := b.check(5, 19, "ingress")
	same(t, "after: allowed", v.Allow, false)
	same(t, "after: code", v.Code, "quota.expired")
	same(t, "balance", b.balance(acc), 0)
	same(t, "entries", b.entries(acc), "opening 100, usage -40, reset -60")
	same(t, "wallet", b.ops(5), "100 pending, -60 pending")

	_, err := b.l.OpenAccount(b.ctx, AccountInput{CategoryID: cat, UserID: 6, Share: 100}, 1)
	invalid(t, "a share of an expired category", err)
}

func TestSharesCannotExceedTheTotal(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}, Total: 300})
	acc := b.account(cat, 5, 200)
	_, err := b.l.OpenAccount(b.ctx, AccountInput{CategoryID: cat, UserID: 6, Share: 150}, 1)
	invalid(t, "a second share past the total", err)
	b.account(cat, 6, 100)
	invalid(t, "raising a share past the total", b.l.SetShare(b.ctx, acc, 201, 1))
	_, err = b.l.SaveCategory(b.ctx, CategoryInput{ID: cat, Name: "DeepSeek", Channels: []int{17}, Period: "none", Total: 299})
	invalid(t, "a total below the shares", err)
	if err := b.l.SetShare(b.ctx, acc, 150, 1); err != nil {
		t.Fatal(err)
	}
	same(t, "lowered share takes effect at once", b.balance(acc), 150)
	same(t, "entries", b.entries(acc), "opening 200, adjust -50")
}

func TestAGroupOfMembersIsAddedTogetherOrNotAtAll(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}, Total: 300})
	group := func(share int64, users ...int) []AccountInput {
		ins := make([]AccountInput, len(users))
		for i, u := range users {
			ins[i] = AccountInput{CategoryID: cat, UserID: u, Share: share}
		}
		return ins
	}
	open := func() int64 {
		return b.number(`SELECT count(*) FROM quota.account WHERE category_id = $1 AND closed_at IS NULL`, cat)
	}

	_, err := b.l.OpenAccounts(b.ctx, group(150, 5, 6, 7), 1)
	invalid(t, "three shares that together pass the total", err)
	same(t, "the refusal states the whole sum", strings.Contains(fmt.Sprint(err), "还想分 $0.0009"), true) // 450 units at 500000 a dollar
	same(t, "none was added", open(), 0)

	ids, err := b.l.OpenAccounts(b.ctx, group(100, 5, 6), 1)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "two were added", len(ids), 2)
	same(t, "first balance", b.balance(ids[0]), 100)
	same(t, "second balance", b.balance(ids[1]), 100)
	same(t, "each wallet gets its share", b.ops(5)+" | "+b.ops(6), "100 pending | 100 pending")

	_, err = b.l.OpenAccounts(b.ctx, group(50, 7, 6), 1)
	invalid(t, "a group with a member who already has a share", err)
	same(t, "the refusal names him", strings.Contains(fmt.Sprint(err), "用户 #6"), true)
	same(t, "the other one of that group was not added", open(), 2)
	same(t, "and his wallet was left alone", b.ops(7), "")

	_, err = b.l.OpenAccounts(b.ctx, nil, 1)
	invalid(t, "nobody chosen", err)
}

func TestCategoriesAndSharesCanBeChanged(t *testing.T) {
	b := start(t)
	one := b.category(CategoryInput{Name: "一", Channels: []int{1}})
	_, err := b.l.SaveCategory(b.ctx, CategoryInput{Name: "二", Channels: []int{1}, Period: "none"})
	invalid(t, "a channel in two categories", err)
	_, err = b.l.SaveCategory(b.ctx, CategoryInput{Name: "一", Period: "none"})
	invalid(t, "two categories of one name", err)

	acc := b.account(one, 5, 100)
	_, err = b.l.OpenAccount(b.ctx, AccountInput{CategoryID: one, UserID: 5, Share: 1}, 1)
	invalid(t, "a second share for the same member", err)
	invalid(t, "removing a category that has members", b.l.CloseCategory(b.ctx, one))

	if err := b.l.Adjust(b.ctx, acc, -30, "扣回", 1); err != nil {
		t.Fatal(err)
	}
	if err := b.l.CloseAccount(b.ctx, acc, 1); err != nil {
		t.Fatal(err)
	}
	same(t, "entries", b.entries(acc), "opening 100, adjust -30, reset -70")
	same(t, "wallet changes add up to nothing", b.number(`SELECT sum(amount) FROM quota.wallet_op WHERE user_id = 5`), 0)
	same(t, "no share any more", b.check(5, 1, "ingress").Code, "quota.not_granted")

	if err := b.l.CloseCategory(b.ctx, one); err != nil {
		t.Fatal(err)
	}
	same(t, "the channel is free again", b.check(5, 1, "ingress").Allow, true)
	b.category(CategoryInput{Name: "一", Channels: []int{1}}) // the name and the channel can be used again
	same(t, "history is kept", b.number(`SELECT count(*) FROM quota.entry WHERE account_id = $1`, acc), 3)
}

func TestChangingTheCalendarGrantsNothing(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "GPT", Channels: []int{30}, Period: "day"})
	acc := b.account(cat, 5, 100)
	b.use(5, 30, 40)
	anchor := time.Date(2026, 10, 2, 0, 0, 0, 0, shanghai)
	if _, err := b.l.SaveCategory(b.ctx, CategoryInput{ID: cat, Name: "GPT", Channels: []int{30}, Period: "month", Anchor: &anchor}); err != nil {
		t.Fatal(err)
	}
	b.tick()
	same(t, "after the change", b.balance(acc), 60)
	b.c.t = time.Date(2027, 1, 2, 0, 0, 1, 0, shanghai)
	b.tick()
	same(t, "at the next boundary of the new calendar", b.balance(acc), 100)
}

func TestATakenOverBalanceLeavesTheWalletAlone(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "GPT", Channels: []int{30}, Period: "month"})
	left := int64(9_000_000)
	acc, err := b.l.OpenAccount(b.ctx, AccountInput{CategoryID: cat, UserID: 11, Share: 15_700_000, Opening: &left, InWallet: true}, 1)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "balance", b.balance(acc), left)
	same(t, "wallet changes", b.ops(11), "")
}

func TestRequestsInFlightHoldPartOfTheBalance(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}, Hold: 100})
	acc := b.account(cat, 5, 100)

	same(t, "first", b.check(5, 17, "egress").Allow, true)
	v := b.check(5, 17, "egress")
	same(t, "second, while the first runs", v.Code, "quota.busy")
	same(t, "the check before the channel is sent to holds nothing but sees the hold", b.check(5, 17, "ingress").Code, "quota.busy")

	// The gate's own refusals report too; they must not free someone else's hold.
	if err := b.l.Report(b.ctx, Report{User: 5, Channel: 17, RequestID: "refused", Refused: true}); err != nil {
		t.Fatal(err)
	}
	same(t, "after a refused request's report", b.check(5, 17, "ingress").Code, "quota.busy")

	// The first request fails upstream: nothing is charged, no log row comes, the report frees the hold.
	if err := b.l.Report(b.ctx, Report{User: 5, Channel: 17, RequestID: "r1"}); err != nil {
		t.Fatal(err)
	}
	same(t, "after the failed request", b.check(5, 17, "egress").Allow, true) // holds again

	// This one is charged: its log row frees the hold and lowers the balance in the same step.
	b.log(logConsume, 5, 17, 60, "r2")
	if err := b.l.Report(b.ctx, Report{User: 5, Channel: 17, RequestID: "r2", Quota: 60}); err != nil {
		t.Fatal(err)
	}
	same(t, "balance", b.balance(acc), 40)
	v = b.check(5, 17, "ingress")
	same(t, "after the charged request", v.Allow, true)
	same(t, "what is left", *v.Remaining, 40)

	// A request that never reports back stops holding after a while.
	same(t, "third", b.check(5, 17, "egress").Allow, true)
	same(t, "fourth", b.check(5, 17, "egress").Code, "quota.busy")
	b.c.forward(11 * time.Minute)
	same(t, "after the hold's lifetime", b.check(5, 17, "ingress").Allow, true)

	// A retry on another channel is the same request: it takes no second hold.
	v, err := b.l.Check(b.ctx, CheckRequest{User: 5, Channel: 17, Stage: "egress", Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	same(t, "a retry passes", v.Allow, true)
	same(t, "a retry holds nothing", b.check(5, 17, "ingress").Allow, true)
}

func TestSeveralRequestsAtOnceOvershootByOneAtMost(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}, Hold: 100})
	b.account(cat, 5, 250)
	passed := 0
	for range 6 {
		if b.check(5, 17, "egress").Allow {
			passed++
		}
	}
	same(t, "passed of six", passed, 3) // 250, 150 and 50 were left when they asked
}

func TestTheHoldFollowsRecentRequests(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	b.account(cat, 5, 1000)
	view := func() int64 {
		o, err := b.l.Overview(b.ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		return o.Categories[0].HoldSize
	}
	same(t, "with no history: the floor", view(), 10)
	b.use(5, 17, 77)
	b.use(5, 17, 12)
	b.c.forward(61 * time.Second)
	same(t, "the dearest recent request", view(), 77)
}

func TestBeforeAChannelIsChosen(t *testing.T) {
	b := start(t)
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	if _, err := b.db.Exec(b.ctx, `INSERT INTO abilities VALUES
		('default', 'deepseek', 17, true),
		('default', 'mixed', 17, true), ('default', 'mixed', 18, true),
		('default', 'off', 17, true), ('default', 'off', 18, false)`); err != nil {
		t.Fatal(err)
	}
	ask := func(model string) Verdict {
		v, err := b.l.Check(b.ctx, CheckRequest{User: 5, Group: "default", Model: model, Stage: "ingress"})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	same(t, "every channel is in a category he has no share of", ask("deepseek").Code, "quota.not_granted")
	same(t, "one channel is outside the categories", ask("mixed").Allow, true)
	same(t, "the outside channel is switched off", ask("off").Code, "quota.not_granted")
	same(t, "nothing known about the model", ask("other").Allow, true)
	b.account(cat, 5, 100)
	b.c.forward(16 * time.Second)
	same(t, "with a share", ask("deepseek").Allow, true)
}

type fakeAPI struct {
	calls []string
	err   error
}

func (f *fakeAPI) AdjustWallet(_ context.Context, user int, delta int64) error {
	f.calls = append(f.calls, fmt.Sprintf("%d %+d", user, delta))
	return f.err
}

func (f *fakeAPI) took() string {
	out := strings.Join(f.calls, ", ")
	f.calls = nil
	return out
}

func TestTheWalletFollowsTheBalances(t *testing.T) {
	b := start(t)
	api := &fakeAPI{}
	push := func() {
		t.Helper()
		if err := b.l.PushWallet(b.ctx, api, 1); err != nil {
			t.Fatal(err)
		}
	}
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	acc := b.account(cat, 5, 100)
	push()
	same(t, "a new share", api.took(), "5 +100")

	// Several changes waiting for one member go as one.
	if err := b.l.SetShare(b.ctx, acc, 150, 1); err != nil {
		t.Fatal(err)
	}
	if err := b.l.Adjust(b.ctx, acc, -20, "", 1); err != nil {
		t.Fatal(err)
	}
	push()
	same(t, "two changes", api.took(), "5 +30")
	push()
	same(t, "nothing waiting", api.took(), "")

	// New API refuses: the change is kept as failed until the administrator retries it.
	api.err = &Rejected{Message: "No permission"}
	if err := b.l.Adjust(b.ctx, acc, 5, "", 1); err != nil {
		t.Fatal(err)
	}
	push()
	same(t, "refused", b.ops(5), "100 done, 50 done, -20 done, 5 failed")
	api.took()
	api.err = nil
	push()
	same(t, "a failed change is not sent again by itself", api.took(), "")
	failed := b.number(`SELECT id FROM quota.wallet_op WHERE state = 'failed'`)
	if err := b.l.RetryWallet(b.ctx, failed); err != nil {
		t.Fatal(err)
	}
	push()
	same(t, "after the retry", api.took(), "5 +5")

	// No answer: the change may or may not have gone through. Nothing more is sent for this member until it is known.
	api.err = errors.New("connection reset")
	if err := b.l.Adjust(b.ctx, acc, 7, "", 1); err != nil {
		t.Fatal(err)
	}
	push()
	api.took()
	api.err = nil
	if err := b.l.Adjust(b.ctx, acc, 1, "", 1); err != nil {
		t.Fatal(err)
	}
	push()
	same(t, "while one outcome is unknown", api.took(), "")
	age := func() {
		if _, err := b.db.Exec(b.ctx, `UPDATE quota.wallet_op SET sent_at = now() - interval '2 minutes' WHERE state = 'sending'`); err != nil {
			t.Fatal(err)
		}
	}
	// New API's log shows that the change went through: it is not sent again.
	age()
	if _, err := b.db.Exec(b.ctx, `INSERT INTO logs (user_id, created_at, type, other) VALUES (5, 0, 1, $1)`,
		`{"admin_info":{"admin_id":1},"op":{"action":"user.quota_add","params":{"mode":"add","requested_quota":7,"target_user_id":5}}}`); err != nil {
		t.Fatal(err)
	}
	push()
	same(t, "found in New API's log", api.took(), "5 +1")

	// No such row: it never arrived, and is sent again.
	api.err = errors.New("connection reset")
	if err := b.l.Adjust(b.ctx, acc, -9, "", 1); err != nil {
		t.Fatal(err)
	}
	push()
	api.took()
	api.err = nil
	age()
	push()
	same(t, "not found in New API's log", api.took(), "5 -9")
	same(t, "all done", b.number(`SELECT count(*) FROM quota.wallet_op WHERE state <> 'done'`), 0)
	same(t, "the wallet got what the balance holds", b.number(`SELECT sum(amount) FROM quota.wallet_op`), b.balance(acc))
}

func TestChangesWaitWhileNewAPITurnsTheTokenAway(t *testing.T) {
	b := start(t)
	api := &fakeAPI{err: &Unauthorized{Message: "Unauthorized, the access token has expired"}}
	cat := b.category(CategoryInput{Name: "DeepSeek", Channels: []int{17}})
	acc := b.account(cat, 5, 100)
	if err := b.l.Adjust(b.ctx, acc, 20, "", 1); err != nil {
		t.Fatal(err)
	}
	var unauthorized *Unauthorized
	err := b.l.PushWallet(b.ctx, api, 1)
	same(t, "the push stops at the token", errors.As(err, &unauthorized), true)
	same(t, "the member's two changes were tried as one", api.took(), "5 +120")
	same(t, "they wait, not failed", b.ops(5), "100 pending, 20 pending")
	same(t, "nothing is left half sent", b.number(`SELECT count(*) FROM quota.wallet_op WHERE batch IS NOT NULL OR sent_at IS NOT NULL`), 0)

	api.err = nil
	if err := b.l.PushWallet(b.ctx, api, 1); err != nil {
		t.Fatal(err)
	}
	same(t, "once New API takes the token", api.took(), "5 +120")
	same(t, "done", b.ops(5), "100 done, 20 done")
}

func TestAChangedNewAPITableStopsTheService(t *testing.T) {
	db := pool(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `ALTER TABLE logs RENAME COLUMN request_id TO req`); err != nil {
		t.Fatal(err)
	}
	_, err := Open(ctx, db, db, Options{})
	if err == nil || !strings.Contains(err.Error(), "request_id") {
		t.Errorf("got %v, want a refusal that names the column", err)
	}
}

func TestOnlyOneCopyRuns(t *testing.T) {
	db := pool(t)
	ctx := context.Background()
	first, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	if err := Lock(ctx, first.Conn()); err != nil {
		t.Fatal(err)
	}
	defer first.Conn().Exec(ctx, `SELECT pg_advisory_unlock_all()`)
	if err := Lock(ctx, second.Conn()); err == nil {
		t.Error("a second copy got the lock")
	}
}
