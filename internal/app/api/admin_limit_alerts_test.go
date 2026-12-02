package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	adminapp "github.com/aliking1367/next/internal/app/admin"
	telegramapp "github.com/aliking1367/next/internal/app/telegram"
)

func TestAdminLimitAlertsDue(t *testing.T) {
	cases := []struct {
		admin adminLimitState
		send  string
	}{
		{adminLimitState{usersLimit: 100, users: 89}, ""},
		{adminLimitState{usersLimit: 100, users: 90}, "users10"},
		{adminLimitState{usersLimit: 100, users: 95}, "users5"},
		{adminLimitState{usersLimit: 100, users: 120}, "users5"},
		{adminLimitState{dataLimit: 10 << 30, used: 10<<30 - 600<<20}, ""},
		{adminLimitState{dataLimit: 10 << 30, used: 10<<30 - 400<<20}, "data500"},
		{adminLimitState{usersLimit: 10, users: 8, dataLimit: 1 << 30, used: 1 << 30}, "users5,data500"},
	}
	for _, c := range cases {
		_, send := adminLimitAlertsDue(c.admin)
		if got := strings.Join(send, ","); got != c.send {
			t.Fatalf("%+v: send %q, want %q", c.admin, got, c.send)
		}
	}
}

func TestAdminLimitAlertsSendOnceAndAgainAfterARaise(t *testing.T) {
	server, db := testAdminServer(t)
	createSettingsTables(t, db)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS admin_limit_alerts (admin_id BIGINT NOT NULL, alert VARCHAR(32) NOT NULL, sent_at BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (admin_id, alert))`); err != nil {
		t.Fatal(err)
	}
	insertMasterAPIAdmin(t, db, 2, "seller", "pass123", adminapp.RoleStandard, adminapp.StatusActive)
	insertMasterAPIAdmin(t, db, 3, "nochat", "pass123", adminapp.RoleStandard, adminapp.StatusActive)
	if _, err := db.Exec(`UPDATE admins SET telegram_id = 555, users_limit = 20 WHERE username = 'seller'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE admins SET users_limit = 5 WHERE username = 'nochat'`); err != nil {
		t.Fatal(err)
	}
	setUsers := func(adminID, n int) {
		t.Helper()
		_, _ = db.Exec(`DELETE FROM users WHERE admin_id = ?`, adminID)
		for i := 0; i < n; i++ {
			if _, err := db.Exec(`INSERT INTO users (username, admin_id, status) VALUES (?, ?, 'active')`, "u", adminID); err != nil {
				t.Fatal(err)
			}
		}
	}

	var texts []string
	var chats []float64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent map[string]any
		_ = json.Unmarshal(body, &sent)
		texts = append(texts, sent["text"].(string))
		chats = append(chats, sent["chat_id"].(float64))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	server.telegramRepo = telegramapp.NewRepository(db, "sqlite")
	server.telegramSender = telegramapp.NewSender(server.telegramRepo, api.URL)
	if _, err := db.Exec(`INSERT INTO telegram_settings (id, api_token, use_telegram, admin_chat_ids) VALUES (1, 'token', 1, '[111]')`); err != nil {
		t.Fatal(err)
	}
	failed := map[int64]time.Time{}
	check := func() { server.checkAdminLimitAlerts(t.Context(), failed) }

	setUsers(2, 9)
	setUsers(3, 5)
	check()
	if len(texts) != 0 {
		t.Fatalf("warned with 11 users left: %q", texts)
	}
	setUsers(2, 10)
	check()
	check()
	if len(texts) != 1 || chats[0] != 555 || !strings.Contains(texts[0], "10 از 20") || !strings.Contains(texts[0], "10 کاربر") {
		t.Fatalf("10-left warning: %q", texts)
	}
	setUsers(2, 16)
	check()
	check()
	if len(texts) != 2 || !strings.Contains(texts[1], "4 کاربر") {
		t.Fatalf("5-left warning: %q", texts)
	}

	// The limit raised, then reached again: the warnings go out again.
	if _, err := db.Exec(`UPDATE admins SET users_limit = 100 WHERE username = 'seller'`); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := db.Exec(`UPDATE admins SET users_limit = 20 WHERE username = 'seller'`); err != nil {
		t.Fatal(err)
	}
	check()
	if len(texts) != 3 {
		t.Fatalf("no warning after the limit came back: %q", texts)
	}

	// Data: under 500 MB left.
	if _, err := db.Exec(`UPDATE admins SET data_limit = ?, users_usage = ? WHERE username = 'seller'`, int64(10)<<30, int64(10)<<30-int64(300)<<20); err != nil {
		t.Fatal(err)
	}
	check()
	check()
	if len(texts) != 4 || !strings.Contains(texts[3], "300 مگابایت") {
		t.Fatalf("data warning: %q", texts)
	}
}
