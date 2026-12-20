-- qits-4232: the id of the target's live onboarding TARGET token (qits-onboarding), minted with every
-- install line on declare and rotation, and revoked on the next rotation and on decommission. The
-- token itself is never stored: it is answered once, inside the install line.
alter table target
    add column onboarding_token_id uuid;
