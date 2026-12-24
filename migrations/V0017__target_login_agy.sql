-- qits-5160: the Antigravity CLI's (agy) sign-in on a target, beside claude's and kimi's.
--
-- Like login_kimi it has no default: null until a runner's probe answers for it, and a view, an
-- event and a sign-in issue read null as UNKNOWN. A runner that predates agy sends no agy, which
-- qits-system stores as UNKNOWN.
alter table target
    add column login_agy text check (login_agy in ('PRESENT', 'ABSENT', 'UNKNOWN'));
