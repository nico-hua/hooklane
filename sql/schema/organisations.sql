BEGIN;

CREATE TABLE IF NOT EXISTS organisations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Unicode White_Space 与 Go strings.TrimSpace 的首尾空白定义一致。
    name TEXT NOT NULL CHECK (
        char_length(name) BETWEEN 1 AND 100
        AND name = btrim(name,
            U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003' ||
            U&'\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')
    ),
    owner_id UUID NOT NULL UNIQUE REFERENCES users(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS organisation_members (
    organisation_id UUID NOT NULL REFERENCES organisations(id),
    user_id UUID NOT NULL REFERENCES users(id),
    role_type TEXT NOT NULL CHECK (role_type IN ('owner', 'member')),
    joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (organisation_id, user_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS organisation_members_one_owner
    ON organisation_members (organisation_id) WHERE role_type = 'owner';
CREATE INDEX IF NOT EXISTS organisation_members_by_user
    ON organisation_members (user_id, joined_at, organisation_id);

CREATE TABLE IF NOT EXISTS organisation_invites (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    organisation_id UUID NOT NULL REFERENCES organisations(id),
    inviter_id UUID NOT NULL REFERENCES users(id),
    invitee_id UUID NOT NULL REFERENCES users(id),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'accepted', 'declined', 'expired')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL DEFAULT (statement_timestamp() + interval '336 hours'),
    responded_at TIMESTAMPTZ,
    CHECK (invitee_id <> inviter_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS organisation_invites_one_pending
    ON organisation_invites (organisation_id, invitee_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS organisation_invites_notifications
    ON organisation_invites (invitee_id, status, created_at DESC, id DESC);

COMMIT;
