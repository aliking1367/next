package api

import (
	"context"
	"testing"
	"time"
)

func TestTSinFailoverSwitchesByTheNodeReports(t *testing.T) {
	server, _ := setupTSinNodeReports(t)
	ctx := context.Background()
	key := server.tsinReportKey(ctx)
	if _, err := server.db.ExecContext(ctx, `INSERT INTO nodes (id, name, address, port, api_port, status) VALUES (7, 'France', '10.1.1.1', 62050, 62051, 'connected')`); err != nil {
		t.Logf("node row: %v", err)
	}
	config := tsinFailoverConfig{
		SubURL: "https://example.com/sub", Auto: true, DelayMinutes: 5,
		Outbounds: []any{map[string]any{"protocol": "vless", "tag": "a"}}, OutboundsAt: time.Now().Unix(),
	}
	if err := server.saveTSinFailover(ctx, config); err != nil {
		t.Fatal(err)
	}
	watch := newTSinFailoverWatch()
	report := func(handshakeAge int64) {
		time.Sleep(5 * time.Millisecond)
		if recorder := postTSinReport(server, key, map[string]any{"dc": "dc1", "handshake_age": handshakeAge}); recorder.Code != 200 {
			t.Fatalf("report: %d %s", recorder.Code, recorder.Body.String())
		}
		server.checkTSinFailover(ctx, watch)
	}
	state := func() (bool, bool) {
		t.Helper()
		loaded, err := server.loadTSinFailover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		entry, on := loaded.State[tsinNodeTarget]
		return on, entry.Forced
	}
	syncs := func() int {
		var n int
		_ = server.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM node_operations WHERE operation_type = 'sync_config' AND node_id = 7`).Scan(&n)
		return n
	}

	report(600)
	if on, _ := state(); on {
		t.Fatal("switched on at the first down report")
	}
	watch.downSince[tsinNodeTarget] = time.Now().Add(-6 * time.Minute)
	report(660)
	if on, forced := state(); !on || forced {
		t.Fatalf("not switched on after the wait: on=%v forced=%v", on, forced)
	}
	if syncs() == 0 {
		t.Fatal("the node was not told to rebuild its config")
	}

	report(20)
	if on, _ := state(); !on {
		t.Fatal("switched back at the first good report")
	}
	before := syncs()
	watch.upSince[tsinNodeTarget] = time.Now().Add(-4 * time.Minute)
	report(20)
	if on, _ := state(); on {
		t.Fatal("not switched back after T.Sin worked again")
	}
	if syncs() <= before {
		t.Fatal("the node was not told to rebuild after switching back")
	}

	// Turned on by hand, it stays on while T.Sin works.
	loaded, _ := server.loadTSinFailover(ctx)
	if err := server.switchTSinFailover(ctx, &loaded, tsinNodeTarget, true, true, "by hand"); err != nil {
		t.Fatal(err)
	}
	report(20)
	watch.upSince[tsinNodeTarget] = time.Now().Add(-10 * time.Minute)
	report(20)
	if on, forced := state(); !on || !forced {
		t.Fatal("a switch turned on by hand was turned off by itself")
	}

	// Auto off: a long outage changes nothing.
	loaded, _ = server.loadTSinFailover(ctx)
	loaded.Auto = false
	delete(loaded.State, tsinNodeTarget)
	_ = server.saveTSinFailover(ctx, loaded)
	report(900)
	watch.downSince[tsinNodeTarget] = time.Now().Add(-time.Hour)
	report(960)
	if on, _ := state(); on {
		t.Fatal("switched on with auto off")
	}
}
