-- The ledger's own tables, in the schema quota (see deploy/privileges.sql for who creates it).
-- Applied at every start; every statement is safe to repeat.
-- Amounts are New API quota units (500000 units = 1 US dollar unless the site changed it).

CREATE TABLE IF NOT EXISTS quota.meta (
  key   text PRIMARY KEY,
  value text NOT NULL
);

-- A category is a set of New API channels that share one quota.
CREATE TABLE IF NOT EXISTS quota.category (
  id         serial PRIMARY KEY,
  name       text NOT NULL,
  period     text NOT NULL DEFAULT 'none' CHECK (period IN ('none', 'day', 'week', 'month')),
  anchor     timestamptz NOT NULL DEFAULT now(),  -- start of period 0; later periods follow from it
  carry      boolean NOT NULL DEFAULT false,      -- false: every period starts again from the share
  expires    timestamptz,                         -- period 'none' only: balances end here
  total      bigint NOT NULL DEFAULT 0 CHECK (total >= 0),  -- 0: no cap on the sum of shares
  hold       bigint NOT NULL DEFAULT 0 CHECK (hold >= 0),   -- kept back per request in flight; 0: from recent requests
  closed_at  timestamptz,                         -- a removed category keeps its history
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS category_name ON quota.category (name) WHERE closed_at IS NULL;

-- A channel belongs to one category at most.
CREATE TABLE IF NOT EXISTS quota.category_channel (
  channel_id   integer PRIMARY KEY,
  category_id  integer NOT NULL REFERENCES quota.category (id) ON DELETE CASCADE,
  since_log_id bigint NOT NULL DEFAULT 0  -- New API's last log id when the channel joined: rows up to it are not this category's
);
ALTER TABLE quota.category_channel ADD COLUMN IF NOT EXISTS since_log_id bigint NOT NULL DEFAULT 0;

-- One member's share of one category.
CREATE TABLE IF NOT EXISTS quota.account (
  id          bigserial PRIMARY KEY,
  category_id integer NOT NULL REFERENCES quota.category (id),
  user_id     integer NOT NULL,
  share       bigint NOT NULL CHECK (share >= 0),  -- granted per period, or once when the category has no period
  balance     bigint NOT NULL DEFAULT 0,           -- below zero after an overshoot
  period_no   integer NOT NULL DEFAULT 0,          -- last period granted, counted from the category anchor
  closed_at   timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  since_log_id bigint NOT NULL DEFAULT 0           -- New API's last log id when the share was opened: rows up to it were used without it
);
ALTER TABLE quota.account ADD COLUMN IF NOT EXISTS since_log_id bigint NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX IF NOT EXISTS account_open ON quota.account (category_id, user_id) WHERE closed_at IS NULL;

-- Every change of a balance, in order. The balance column of account is the sum of these.
CREATE TABLE IF NOT EXISTS quota.entry (
  id         bigserial PRIMARY KEY,
  account_id bigint NOT NULL REFERENCES quota.account (id),
  kind       text NOT NULL CHECK (kind IN ('opening', 'grant', 'adjust', 'reset', 'usage', 'refund')),
  amount     bigint NOT NULL,           -- signed: positive adds to the balance
  balance    bigint NOT NULL,           -- the balance after this entry
  at         timestamptz NOT NULL,      -- when it took effect; the log's time for usage and refund
  log_id     bigint,                    -- the New API log row, for usage and refund
  channel_id integer,
  model      text,
  request_id text,
  note       text NOT NULL DEFAULT '',
  actor      integer                    -- New API user id of the administrator; null: the service
);
CREATE UNIQUE INDEX IF NOT EXISTS entry_log ON quota.entry (log_id) WHERE log_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS entry_account ON quota.entry (account_id, id);

-- Billed use of a category by a user who holds no open share of it (the gate was off, or not bound yet).
CREATE TABLE IF NOT EXISTS quota.stray (
  log_id      bigint PRIMARY KEY,
  category_id integer NOT NULL,
  user_id     integer NOT NULL,
  channel_id  integer NOT NULL,
  amount      bigint NOT NULL,
  model       text,
  at          timestamptz NOT NULL
);

-- Changes still to be made to a member's New API wallet, so that it moves with his balances.
CREATE TABLE IF NOT EXISTS quota.wallet_op (
  id         bigserial PRIMARY KEY,
  user_id    integer NOT NULL,
  amount     bigint NOT NULL,           -- signed: what to add to the wallet
  entry_id   bigint REFERENCES quota.entry (id),
  state      text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'sending', 'done', 'failed')),
  batch      bigint,                    -- ops sent to New API as one change share a batch
  log_floor  bigint,                    -- highest New API log id when the batch was sent
  sent_at    timestamptz,
  error      text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  done_at    timestamptz
);
CREATE INDEX IF NOT EXISTS wallet_op_open ON quota.wallet_op (user_id, id) WHERE state IN ('pending', 'sending');
