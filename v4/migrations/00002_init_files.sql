-- +goose Up
CREATE TABLE files (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id         uuid        NOT NULL,
    filename         text        NOT NULL,
    content_type     text        NOT NULL,
    size_bytes       bigint      NOT NULL,
    storage_key      text        NOT NULL UNIQUE,
    share_token      text        UNIQUE,
    share_expires_at timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX files_owner_idx ON files (owner_id, created_at DESC);

-- +goose Down
DROP TABLE files;
