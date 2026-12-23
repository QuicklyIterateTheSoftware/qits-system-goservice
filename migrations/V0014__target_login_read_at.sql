-- qits-4834: a login probe that got no answer says nothing about the login.
-- login_read_at is when a probe last answered for claude (PRESENT or ABSENT);
-- login_unanswered_since is when the first probe with no answer since then came,
-- null while the last one answered. Until it is LOGIN_UNANSWERED_GRACE old,
-- the last answer stands.
alter table target add column login_read_at timestamptz;
alter table target add column login_unanswered_since timestamptz;
update target set login_read_at = login_checked_at
 where login_claude in ('PRESENT', 'ABSENT');
