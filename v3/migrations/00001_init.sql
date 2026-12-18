-- +goose Up
-- +goose StatementBegin
CREATE TYPE file_status AS ENUM ('pending', 'ready', 'deleted');

CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text        NOT NULL,
    password_hash text        NOT NULL,
    display_name  text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_lower_uq ON users (lower(email));

CREATE TABLE refresh_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash bytea       NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refresh_tokens_user_idx ON refresh_tokens (user_id);

CREATE TABLE files (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id            uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name                text        NOT NULL,
    mime_type           text        NOT NULL DEFAULT 'application/octet-stream',
    size_bytes          bigint      NOT NULL CHECK (size_bytes >= 0),
    checksum_sha256     text        NOT NULL DEFAULT '',
    status              file_status NOT NULL DEFAULT 'pending',
    s3_key              text        NOT NULL UNIQUE,
    multipart_upload_id text        NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX files_owner_created_idx ON files (owner_id, created_at DESC, id DESC)
    WHERE status = 'ready';
-- для фоновой чистки «зависших» загрузок
CREATE INDEX files_pending_idx ON files (created_at) WHERE status = 'pending';

CREATE TABLE share_links (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    file_id        uuid        NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    token          text        NOT NULL UNIQUE,
    password_hash  text        NOT NULL DEFAULT '',
    expires_at     timestamptz,
    max_downloads  integer     NOT NULL DEFAULT 0,
    download_count integer     NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX share_links_file_idx ON share_links (file_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE share_links;
DROP TABLE files;
DROP TABLE refresh_tokens;
DROP TABLE users;
DROP TYPE file_status;
-- +goose StatementEnd
