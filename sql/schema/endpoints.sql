BEGIN;

CREATE TABLE IF NOT EXISTS endpoints (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id UUID NOT NULL REFERENCES projects(id),
    name TEXT NOT NULL CHECK (
        char_length(name) BETWEEN 1 AND 100
        AND name = btrim(name,
            U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003' ||
            U&'\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')
    ),
    target_url TEXT NOT NULL CHECK (char_length(target_url) BETWEEN 1 AND 2048),
    description TEXT NOT NULL DEFAULT '' CHECK (char_length(description) <= 500),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT endpoints_project_name_key UNIQUE (project_id, name)
);

CREATE INDEX IF NOT EXISTS endpoints_by_project_created
    ON endpoints (project_id, created_at DESC, id DESC);

COMMIT;
