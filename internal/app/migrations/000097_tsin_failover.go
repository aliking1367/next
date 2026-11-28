package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddNamedMigrationContext("000097_tsin_failover.go", up000097TSinFailover, emptyDown)
}

// up000097TSinFailover keeps the T.Sin backup subscription: its link, whether
// the panel switches to it by itself after delay_minutes of T.Sin being down,
// the outbounds last read from it (JSON) and, in state, the servers it is on
// now (JSON, by target).
func up000097TSinFailover(ctx context.Context, tx *sql.Tx) error {
	return createTable(ctx, tx, activeDialect(), "tsin_failover", `
CREATE TABLE tsin_failover (
	id INTEGER NOT NULL PRIMARY KEY,
	sub_url TEXT NULL,
	auto BOOLEAN NOT NULL DEFAULT 0,
	delay_minutes INTEGER NOT NULL DEFAULT 5,
	outbounds TEXT NULL,
	outbounds_at BIGINT NOT NULL DEFAULT 0,
	outbounds_error TEXT NULL,
	state TEXT NULL
)`, `
CREATE TABLE tsin_failover (
	id INT NOT NULL PRIMARY KEY,
	sub_url TEXT NULL,
	auto BOOLEAN NOT NULL DEFAULT 0,
	delay_minutes INT NOT NULL DEFAULT 5,
	outbounds MEDIUMTEXT NULL,
	outbounds_at BIGINT NOT NULL DEFAULT 0,
	outbounds_error TEXT NULL,
	state TEXT NULL
)`)
}
