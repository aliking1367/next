package migrations

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

func init() {
	goose.AddNamedMigrationContext("000098_admin_limit_alerts.go", up000098AdminLimitAlerts, emptyDown)
}

// up000098AdminLimitAlerts remembers which limit warnings an admin was sent on
// Telegram (few users left, little data left), so each goes out once and
// again only after the limit was raised and reached again.
func up000098AdminLimitAlerts(ctx context.Context, tx *sql.Tx) error {
	return createTable(ctx, tx, activeDialect(), "admin_limit_alerts", `
CREATE TABLE admin_limit_alerts (
	admin_id BIGINT NOT NULL,
	alert VARCHAR(32) NOT NULL,
	sent_at BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (admin_id, alert)
)`, `
CREATE TABLE admin_limit_alerts (
	admin_id BIGINT NOT NULL,
	alert VARCHAR(32) NOT NULL,
	sent_at BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (admin_id, alert)
)`)
}
