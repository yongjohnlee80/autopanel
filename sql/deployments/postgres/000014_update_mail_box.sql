-- 000014: a member's mailbox: the join of one user to one mail account.
--
-- mail_box: one row joins a user of AutoPanel to an account of the mail
-- server, and names the app password that opens the mailbox for the mail
-- page. Nothing in it is secret: the app password's secret is sealed in the
-- vault, under the row's user.
--   id         the join's own name: random, made with the row, and never given
--              twice. A join ended and made again, for the same user and the
--              same account, is another join: a write that names the first
--              changes nothing of the second, whatever their generations
--   user_id    at most one mailbox a user. A user with a row is not removed:
--              the join is ended first
--   account    the mail server's id of the account: at most one user a mailbox
--   address    the account's address when it was joined. An account found
--              under another address is not the one that was joined
--   state      joining | joined | ending | broken: how far a join or its end
--              got. The store and the mail server cannot commit together, so
--              each step is written before the next is taken
--   gen        the row's generation. Every write adds one and names the join
--              and the generation it read: a write that finds another
--              changes nothing
--   way_id     the app password's id at the mail server; '' while there is none
--   way_made   when that one was made, Unix seconds; 0 while there is none
--   joined_at  when the row was written, Unix seconds
--   joined_by  who asked for the join
CREATE TABLE IF NOT EXISTS mail_box (
  id        text COLLATE "C" NOT NULL UNIQUE,
  user_id   bigint PRIMARY KEY REFERENCES app_user(id) ON DELETE RESTRICT,
  account   text COLLATE "C" NOT NULL UNIQUE,
  address   text COLLATE "C" NOT NULL,
  state     text COLLATE "C" NOT NULL,
  gen       bigint NOT NULL DEFAULT 1,
  way_id    text COLLATE "C" NOT NULL DEFAULT '',
  way_made  bigint NOT NULL DEFAULT 0,
  joined_at bigint NOT NULL,
  joined_by text COLLATE "C" NOT NULL
);
