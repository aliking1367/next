package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aliking1367/next/internal/app/logging"
	telegramapp "github.com/aliking1367/next/internal/app/telegram"
)

// Admins with a Telegram ID hear from the panel's bot before they run out:
// when 10 and then 5 users are left of their users limit, and when less than
// 500 MB is left of their data limit. Each warning goes out once; it can go
// out again only after the limit was raised (or users removed) and the admin
// came close to it again. Admins limited per service are not covered.

const (
	adminLimitAlertEvery = 5 * time.Minute
	// adminLimitRetryAfter spaces out tries for an admin whose Telegram
	// refuses the bot (most often: they never started it).
	adminLimitRetryAfter = 6 * time.Hour

	adminAlertUsers10 = "users10"
	adminAlertUsers5  = "users5"
	adminAlertData500 = "data500"

	adminAlertUsersFew  = 10
	adminAlertUsersLast = 5
	adminAlertDataBytes = int64(500) << 20
)

func (s *Server) runAdminLimitAlerts(ctx context.Context) {
	failed := map[int64]time.Time{}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.checkAdminLimitAlerts(ctx, failed)
			timer.Reset(adminLimitAlertEvery)
		}
	}
}

type adminLimitState struct {
	id         int64
	username   string
	chatID     int64
	usersLimit int64
	users      int64
	dataLimit  int64
	used       int64
}

// adminLimitAlertsDue says, for one admin, which warnings now hold and which
// of them is worth a message: with both user warnings holding at once only
// the closer one is sent.
func adminLimitAlertsDue(admin adminLimitState) (holding map[string]bool, send []string) {
	holding = map[string]bool{}
	if admin.usersLimit > 0 {
		left := admin.usersLimit - admin.users
		if left <= adminAlertUsersFew {
			holding[adminAlertUsers10] = true
		}
		if left <= adminAlertUsersLast {
			holding[adminAlertUsers5] = true
			send = append(send, adminAlertUsers5)
		} else if left <= adminAlertUsersFew {
			send = append(send, adminAlertUsers10)
		}
	}
	if admin.dataLimit > 0 && admin.dataLimit-admin.used < adminAlertDataBytes {
		holding[adminAlertData500] = true
		send = append(send, adminAlertData500)
	}
	return holding, send
}

func adminLimitAlertText(admin adminLimitState, alert string) string {
	switch alert {
	case adminAlertUsers10, adminAlertUsers5:
		left := admin.usersLimit - admin.users
		if left < 0 {
			left = 0
		}
		return fmt.Sprintf("⚠️ %s عزیز، ظرفیت کاربران پنل شما رو به اتمام است.\n\n"+
			"👥 کاربران فعال: %d از %d\n"+
			"➕ ظرفیت باقی‌مانده: %d کاربر\n\n"+
			"برای افزایش ظرفیت با پشتیبانی هماهنگ کنید.", admin.username, admin.users, admin.usersLimit, left)
	case adminAlertData500:
		left := admin.dataLimit - admin.used
		if left < 0 {
			left = 0
		}
		return fmt.Sprintf("⚠️ %s عزیز، حجم پنل شما رو به اتمام است.\n\n"+
			"📦 باقی‌مانده: %d مگابایت\n"+
			"📊 مصرف‌شده: %.1f از %.1f گیگابایت\n\n"+
			"برای شارژ حجم با پشتیبانی هماهنگ کنید.", admin.username, left>>20,
			float64(admin.used)/float64(1<<30), float64(admin.dataLimit)/float64(1<<30))
	}
	return ""
}

func (s *Server) checkAdminLimitAlerts(ctx context.Context, failed map[int64]time.Time) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logging.Warnf(logging.ComponentTelegram, "admin limit alerts failed: %v", recovered)
		}
	}()
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rows, err := s.db.QueryContext(checkCtx, `SELECT a.id, a.username, a.telegram_id, COALESCE(a.users_limit, 0), COALESCE(a.data_limit, 0),
CASE WHEN COALESCE(a.traffic_limit_mode, 'used_traffic') = 'created_traffic' THEN COALESCE(a.created_traffic, 0) ELSE COALESCE(a.users_usage, 0) END,
(SELECT COUNT(*) FROM users u WHERE u.admin_id = a.id AND u.status IN ('active', 'on_hold'))
FROM admins a
WHERE a.telegram_id IS NOT NULL AND a.telegram_id <> 0
AND (COALESCE(a.users_limit, 0) > 0 OR COALESCE(a.data_limit, 0) > 0)
AND COALESCE(a.status, 'active') = 'active'
AND COALESCE(a.role, 'standard') NOT IN ('sudo', 'full_access')
AND COALESCE(a.use_service_traffic_limits, 0) = 0`)
	if err != nil {
		return
	}
	var admins []adminLimitState
	for rows.Next() {
		var admin adminLimitState
		if err := rows.Scan(&admin.id, &admin.username, &admin.chatID, &admin.usersLimit, &admin.dataLimit, &admin.used, &admin.users); err == nil {
			admins = append(admins, admin)
		}
	}
	rows.Close()

	for _, admin := range admins {
		sent := map[string]bool{}
		if alertRows, err := s.db.QueryContext(checkCtx, `SELECT alert FROM admin_limit_alerts WHERE admin_id = ?`, admin.id); err == nil {
			for alertRows.Next() {
				var alert string
				if alertRows.Scan(&alert) == nil {
					sent[alert] = true
				}
			}
			alertRows.Close()
		}
		holding, send := adminLimitAlertsDue(admin)
		// A warning that no longer holds is forgotten, to go out again
		// next time the admin comes close.
		for alert := range sent {
			if !holding[alert] {
				_, _ = s.db.ExecContext(checkCtx, `DELETE FROM admin_limit_alerts WHERE admin_id = ? AND alert = ?`, admin.id, alert)
			}
		}
		for _, alert := range send {
			if sent[alert] {
				continue
			}
			if when, ok := failed[admin.id]; ok && time.Since(when) < adminLimitRetryAfter {
				continue
			}
			chatID := admin.chatID
			_, err := s.telegramSender.SendMessage(checkCtx, telegramapp.MessageRequest{
				Destination:           telegramapp.DestinationRequest{ChatID: &chatID},
				Text:                  adminLimitAlertText(admin, alert),
				DisableWebPagePreview: true,
			})
			if errors.Is(err, telegramapp.ErrNotConfigured) {
				return
			}
			if err != nil {
				failed[admin.id] = time.Now()
				logging.Warnf(logging.ComponentTelegram, "admin limit alert to %s failed: %v", admin.username, err)
				continue
			}
			delete(failed, admin.id)
			now := time.Now().Unix()
			marks := []string{alert}
			if alert == adminAlertUsers5 {
				marks = append(marks, adminAlertUsers10) // the closer warning covers the earlier one
			}
			for _, mark := range marks {
				if sent[mark] {
					continue
				}
				if _, err := s.db.ExecContext(checkCtx, `INSERT INTO admin_limit_alerts (admin_id, alert, sent_at) VALUES (?, ?, ?)`, admin.id, mark, now); err != nil &&
					!strings.Contains(strings.ToLower(err.Error()), "duplicate") && !strings.Contains(strings.ToLower(err.Error()), "unique") {
					logging.Warnf(logging.ComponentTelegram, "admin limit alert record for %s: %v", admin.username, err)
				}
				sent[mark] = true
			}
		}
	}
}
