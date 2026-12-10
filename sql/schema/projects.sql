BEGIN;

CREATE TABLE IF NOT EXISTS projects (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    organisation_id UUID NOT NULL REFERENCES organisations(id),
    name TEXT NOT NULL CHECK (
        char_length(name) BETWEEN 1 AND 100
        AND name = btrim(name,
            U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003' ||
            U&'\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000')
    ),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT projects_organisation_name_key UNIQUE (organisation_id, name)
);

CREATE INDEX IF NOT EXISTS projects_by_organisation_created
    ON projects (organisation_id, created_at DESC, id DESC);

COMMIT;
