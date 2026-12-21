CREATE TABLE users (
    id VARCHAR(64) PRIMARY KEY NOT NULL,
    username VARCHAR(255) UNIQUE NOT NULL,
    password_hash TEXT NOT NULL,
    role VARCHAR(64) NOT NULL,
    api_key_hash VARCHAR(64) UNIQUE,
    created_at TIMESTAMP NOT NULL
);

CREATE TABLE sessions (
    token VARCHAR(64) PRIMARY KEY NOT NULL,
    data BLOB NOT NULL,
    expires_at BIGINT NOT NULL
);

CREATE INDEX sessions_expiry ON sessions (expires_at);
