package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aliking1367/next/internal/app/logging"
	"github.com/aliking1367/next/internal/app/tsin"
	"github.com/aliking1367/next/internal/app/xrayconfig"
)

// The T.Sin backup subscription is the admin's switch for the hours T.Sin is
// down: the configs of a subscription become the countries' way out on the
// T.Sin servers, so users stay connected on the same links. With auto on, the
// panel turns it on for a server whose tunnel has been down for delay minutes
// (from the reports the node sends every minute) and off again once the
// tunnel has worked for tsinFailoverStableFor. Turned on by hand, it stays on
// until turned off by hand. The node's config is built with it while it is
// on, so turning it off leaves nothing behind (xrayconfig.ApplyTSinFailover).

const (
	tsinFailoverDefaultDelay = 5
	// tsinFailoverStableFor is how long T.Sin must work again before the
	// countries go back to it, so a tunnel that flaps does not restart Xray
	// over and over.
	tsinFailoverStableFor = 3 * time.Minute
	// tsinFailoverRefreshEvery is how often the subscription is read again
	// while auto is on, so its configs are current when they are needed.
	tsinFailoverRefreshEvery = 6 * time.Hour
	// tsinFailoverPortsFresh is how old the node's test of the countries may
	// be and still count.
	tsinFailoverPortsFresh = 10 * time.Minute
)

type tsinFailoverConfig struct {
	SubURL         string
	Auto           bool
	DelayMinutes   int
	Outbounds      []any
	OutboundsAt    int64
	OutboundsError string
	State          map[string]xrayconfig.TSinFailoverTarget
}

func (s *Server) loadTSinFailover(ctx context.Context) (tsinFailoverConfig, error) {
	config := tsinFailoverConfig{DelayMinutes: tsinFailoverDefaultDelay, State: map[string]xrayconfig.TSinFailoverTarget{}}
	var subURL, outbounds, outboundsError, state sql.NullString
	var auto sql.NullBool
	var delay, outboundsAt sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT sub_url, auto, delay_minutes, outbounds, outbounds_at, outbounds_error, state FROM tsin_failover WHERE id = 1`).
		Scan(&subURL, &auto, &delay, &outbounds, &outboundsAt, &outboundsError, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return config, nil
	}
	if err != nil {
		return config, err
	}
	config.SubURL = subURL.String
	config.Auto = auto.Bool
	if delay.Int64 > 0 {
		config.DelayMinutes = int(delay.Int64)
	}
	_ = json.Unmarshal([]byte(outbounds.String), &config.Outbounds)
	config.OutboundsAt = outboundsAt.Int64
	config.OutboundsError = outboundsError.String
	_ = json.Unmarshal([]byte(state.String), &config.State)
	if config.State == nil {
		config.State = map[string]xrayconfig.TSinFailoverTarget{}
	}
	return config, nil
}

func (s *Server) saveTSinFailover(ctx context.Context, config tsinFailoverConfig) error {
	outbounds, _ := json.Marshal(config.Outbounds)
	if config.Outbounds == nil {
		outbounds = []byte("[]")
	}
	state, _ := json.Marshal(config.State)
	return s.withTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE tsin_failover SET sub_url = ?, auto = ?, delay_minutes = ?, outbounds = ?, outbounds_at = ?, outbounds_error = ?, state = ? WHERE id = 1`,
			config.SubURL, config.Auto, config.DelayMinutes, string(outbounds), config.OutboundsAt, config.OutboundsError, string(state))
		if err != nil {
			return err
		}
		if affected, err := result.RowsAffected(); err == nil && affected > 0 {
			return nil
		}
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tsin_failover WHERE id = 1`).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return nil // the row is there and already held these values
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tsin_failover (id, sub_url, auto, delay_minutes, outbounds, outbounds_at, outbounds_error, state) VALUES (1, ?, ?, ?, ?, ?, ?, ?)`,
			config.SubURL, config.Auto, config.DelayMinutes, string(outbounds), config.OutboundsAt, config.OutboundsError, string(state))
		return err
	})
}

// refreshTSinFailover reads the subscription again. On failure the configs
// read last time stay, and the error is kept to show.
func (s *Server) refreshTSinFailover(ctx context.Context, config *tsinFailoverConfig) error {
	if strings.TrimSpace(config.SubURL) == "" {
		return errors.New("enter the backup subscription link first")
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	outbounds, err := s.outboundSubs.Preview(fetchCtx, config.SubURL, false)
	if err == nil && len(outbounds) == 0 {
		err = errors.New("the subscription has no config the panel can use")
	}
	if err != nil {
		config.OutboundsError = err.Error()
		return err
	}
	config.Outbounds, config.OutboundsAt, config.OutboundsError = outbounds, time.Now().Unix(), ""
	return nil
}

// tsinFailoverTargets is the servers with a T.Sin tunnel of their own: the
// countries' server and, with a second licence, the direct configs' one. The
// panel's own machine is left out; its configs are built elsewhere.
func (s *Server) tsinFailoverTargets(ctx context.Context, settings tsinSettings) []string {
	var targets []string
	for _, target := range []string{settings.Target, s.loadTSinDirectTarget(ctx)} {
		if target == "" || target == xrayconfig.MasterTargetID {
			continue
		}
		duplicate := false
		for _, have := range targets {
			duplicate = duplicate || have == target
		}
		if !duplicate {
			targets = append(targets, target)
		}
	}
	return targets
}

// syncTSinFailoverTarget has the node build its config again, with or without
// the backup subscription.
func (s *Server) syncTSinFailoverTarget(ctx context.Context, target string) error {
	nodeID, err := strconv.ParseInt(strings.TrimPrefix(target, xrayconfig.NodePrefix), 10, 64)
	if err != nil || !strings.HasPrefix(target, xrayconfig.NodePrefix) {
		return fmt.Errorf("%s is not a node", target)
	}
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		return enqueueNodeOperationTx(ctx, tx, "sync_config", &nodeID, nil, map[string]any{"node_id": nodeID, "reason": "tsin_failover"})
	}); err != nil {
		return err
	}
	s.kickNodeOperationsSoon()
	return nil
}

// switchTSinFailover turns the backup on or off for target, saves it and has
// the node rebuild. The caller holds tsinApplyMu.
func (s *Server) switchTSinFailover(ctx context.Context, config *tsinFailoverConfig, target string, on, forced bool, reason string) error {
	if on {
		if len(config.Outbounds) == 0 {
			return errors.New("the backup subscription has no configs yet; save its link first")
		}
		config.State[target] = xrayconfig.TSinFailoverTarget{Since: time.Now().Unix(), Forced: forced, Reason: reason}
	} else {
		delete(config.State, target)
	}
	if err := s.saveTSinFailover(ctx, *config); err != nil {
		return err
	}
	return s.syncTSinFailoverTarget(ctx, target)
}

type tsinFailoverRequest struct {
	SubURL       *string `json:"sub_url"`
	Auto         *bool   `json:"auto"`
	DelayMinutes *int    `json:"delay_minutes"`
	// Action is "refresh" (read the subscription again), "on" (switch every
	// T.Sin server to it now) or "off" (back to T.Sin now).
	Action string `json:"action"`
}

func (s *Server) handleCoreTSinFailover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := requireServiceSudo(r); err != nil {
		writeServiceError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if r.Method == http.MethodGet {
		config, err := s.loadTSinFailover(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		settings, _ := s.loadTSinSettings(ctx)
		writeJSON(w, http.StatusOK, s.tsinFailoverView(ctx, settings, config))
		return
	}

	var request tsinFailoverRequest
	if err := decodeOptionalJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !tsinApplyMu.TryLock() {
		writeError(w, http.StatusConflict, "another T.Sin change is still running")
		return
	}
	defer tsinApplyMu.Unlock()

	config, err := s.loadTSinFailover(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	settings, err := s.loadTSinSettings(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if request.DelayMinutes != nil {
		if *request.DelayMinutes < 1 || *request.DelayMinutes > 120 {
			writeError(w, http.StatusUnprocessableEntity, "the wait must be between 1 and 120 minutes")
			return
		}
		config.DelayMinutes = *request.DelayMinutes
	}
	refresh := request.Action == "refresh"
	if request.SubURL != nil {
		link := strings.TrimSpace(*request.SubURL)
		if link != config.SubURL {
			config.SubURL, config.Outbounds, config.OutboundsAt, config.OutboundsError = link, nil, 0, ""
			refresh = link != ""
		}
	}
	if request.Auto != nil {
		config.Auto = *request.Auto
	}
	if config.Auto && config.SubURL == "" {
		writeError(w, http.StatusUnprocessableEntity, "enter the backup subscription link first")
		return
	}
	if refresh || (request.Action == "on" && config.SubURL != "") {
		if err := s.refreshTSinFailover(ctx, &config); err != nil && (refresh || len(config.Outbounds) == 0) {
			_ = s.saveTSinFailover(ctx, config)
			writeError(w, http.StatusUnprocessableEntity, "could not read the subscription: "+err.Error())
			return
		}
	}
	if err := s.saveTSinFailover(ctx, config); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	targets := s.tsinFailoverTargets(ctx, settings)
	switch request.Action {
	case "on":
		if len(targets) == 0 {
			writeError(w, http.StatusUnprocessableEntity, "the countries do not run on a node, so there is nothing to switch")
			return
		}
		for _, target := range targets {
			if err := s.switchTSinFailover(ctx, &config, target, true, true, "by hand"); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		s.telegramReports.TSinTunnel(context.WithoutCancel(ctx), "ساب پشتیبان T.Sin دستی روشن شد",
			"کشورها الان از کانفیگ‌های ساب پشتیبان بیرون می‌روند.", "تا وقتی خاموشش نکنی روشن می‌ماند.")
	case "off":
		for target := range config.State {
			if err := s.switchTSinFailover(ctx, &config, target, false, false, ""); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		s.telegramReports.TSinTunnel(context.WithoutCancel(ctx), "ساب پشتیبان T.Sin خاموش شد", "کشورها دوباره از تونل T.Sin بیرون می‌روند.")
	default:
		// A new link or a refresh while it is on reaches the servers now.
		if refresh {
			for target := range config.State {
				_ = s.syncTSinFailoverTarget(ctx, target)
			}
		}
	}
	writeJSON(w, http.StatusOK, s.tsinFailoverView(ctx, settings, config))
}

// tsinFailoverView is what the dialog shows: the settings, how many configs
// the subscription gave, and each T.Sin server with its tunnel and switch.
func (s *Server) tsinFailoverView(ctx context.Context, settings tsinSettings, config tsinFailoverConfig) map[string]any {
	servers := []map[string]any{}
	targets := s.tsinFailoverTargets(ctx, settings)
	for target := range config.State {
		known := false
		for _, have := range targets {
			known = known || have == target
		}
		if !known {
			targets = append(targets, target)
		}
	}
	for _, target := range targets {
		server := map[string]any{"target": target, "name": s.tsinFailoverTargetName(ctx, target), "on": false}
		if state, on := config.State[target]; on {
			server["on"], server["since"], server["forced"] = true, state.Since, state.Forced
		}
		if report := s.tsinNode.load(target); report.fresh() {
			server["reported"] = true
			server["tunnel_up"] = s.tsinFailoverHealthy(report, settings)
		}
		servers = append(servers, server)
	}
	return map[string]any{
		"sub_url":         config.SubURL,
		"auto":            config.Auto,
		"delay_minutes":   config.DelayMinutes,
		"outbounds":       len(config.Outbounds),
		"outbounds_at":    config.OutboundsAt,
		"outbounds_error": config.OutboundsError,
		"stable_minutes":  int(tsinFailoverStableFor / time.Minute),
		"servers":         servers,
	}
}

func (s *Server) tsinFailoverTargetName(ctx context.Context, target string) string {
	nodeID, err := strconv.ParseInt(strings.TrimPrefix(target, xrayconfig.NodePrefix), 10, 64)
	if err != nil {
		return target
	}
	var name string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(name, '') FROM nodes WHERE id = ?`, nodeID).Scan(&name); err != nil || name == "" {
		return target
	}
	return name
}

// tsinFailoverHealthy says whether T.Sin works on the server that sent
// report: the tunnel answers and, where the node's test of the countries is
// recent, at least one country in use works through it.
func (s *Server) tsinFailoverHealthy(report *tsinNodeReport, settings tsinSettings) bool {
	if !report.tunnelUp() {
		return false
	}
	if report.PortsAt == 0 || time.Since(time.Unix(report.PortsAt, 0)) > tsinFailoverPortsFresh {
		return true
	}
	var status *tsin.Status
	if parsed, err := tsin.ParseStatus(report.Account); err == nil {
		status = &parsed
	}
	counted := report.countedPorts(status, settings.Countries)
	if len(counted) == 0 {
		return true
	}
	for _, ok := range counted {
		if ok {
			return true
		}
	}
	return false
}

// tsinFailoverWatch is the automatic switch's memory between checks, by
// target: since when T.Sin has been down or up without a break, and the last
// report already counted.
type tsinFailoverWatch struct {
	downSince map[string]time.Time
	upSince   map[string]time.Time
	seen      map[string]time.Time
	notified  map[string]bool
}

func newTSinFailoverWatch() *tsinFailoverWatch {
	return &tsinFailoverWatch{downSince: map[string]time.Time{}, upSince: map[string]time.Time{}, seen: map[string]time.Time{}, notified: map[string]bool{}}
}

// checkTSinFailover runs once a minute after the tunnel check. It only acts
// on fresh reports: a node that stopped reporting keeps whatever it has.
func (s *Server) checkTSinFailover(ctx context.Context, watch *tsinFailoverWatch) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logging.Warnf(logging.ComponentTelegram, "T.Sin backup subscription check failed: %v", recovered)
		}
	}()
	if !tsinApplyMu.TryLock() {
		return
	}
	defer tsinApplyMu.Unlock()
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	config, err := s.loadTSinFailover(checkCtx)
	if err != nil || (!config.Auto && len(config.State) == 0) {
		return
	}
	settings, err := s.loadTSinSettings(checkCtx)
	if err != nil {
		return
	}
	if config.Auto && config.SubURL != "" && time.Since(time.Unix(config.OutboundsAt, 0)) > tsinFailoverRefreshEvery {
		if err := s.refreshTSinFailover(checkCtx, &config); err == nil {
			for target := range config.State {
				_ = s.syncTSinFailoverTarget(checkCtx, target)
			}
		}
		_ = s.saveTSinFailover(checkCtx, config)
	}

	now := time.Now()
	delay := time.Duration(config.DelayMinutes) * time.Minute
	for _, target := range s.tsinFailoverTargets(checkCtx, settings) {
		report := s.tsinNode.load(target)
		if !report.fresh() || !report.ReceivedAt.After(watch.seen[target]) {
			continue
		}
		watch.seen[target] = report.ReceivedAt
		name := s.tsinFailoverTargetName(checkCtx, target)
		if s.tsinFailoverHealthy(report, settings) {
			delete(watch.downSince, target)
			if watch.upSince[target].IsZero() {
				watch.upSince[target] = now
			}
		} else {
			delete(watch.upSince, target)
			if watch.downSince[target].IsZero() {
				watch.downSince[target] = now
			}
		}

		state, on := config.State[target]
		switch {
		case !on && config.Auto && !watch.downSince[target].IsZero() && now.Sub(watch.downSince[target]) >= delay:
			if err := s.switchTSinFailover(checkCtx, &config, target, true, false, "T.Sin down"); err != nil {
				logging.Warnf(logging.ComponentTelegram, "T.Sin backup subscription: could not switch %s on: %v", target, err)
				continue
			}
			s.telegramReports.TSinTunnel(context.WithoutCancel(ctx), "ساب پشتیبان روی "+name+" روشن شد",
				fmt.Sprintf("T.Sin بیش از %d دقیقه قطع بود؛ کشورها الان از کانفیگ‌های ساب پشتیبان بیرون می‌روند.", config.DelayMinutes),
				fmt.Sprintf("وقتی T.Sin %d دقیقه پشت سر هم کار کرد، خودکار برمی‌گردد.", int(tsinFailoverStableFor/time.Minute)))
		case on && !state.Forced && !watch.upSince[target].IsZero() && now.Sub(watch.upSince[target]) >= tsinFailoverStableFor:
			if err := s.switchTSinFailover(checkCtx, &config, target, false, false, ""); err != nil {
				logging.Warnf(logging.ComponentTelegram, "T.Sin backup subscription: could not switch %s off: %v", target, err)
				continue
			}
			s.telegramReports.TSinTunnel(context.WithoutCancel(ctx), "T.Sin روی "+name+" برگشت؛ ساب پشتیبان خاموش شد",
				fmt.Sprintf("مدت استفاده از ساب پشتیبان: حدود %.0f دقیقه", now.Sub(time.Unix(state.Since, 0)).Minutes()))
		case on && state.Forced && !watch.upSince[target].IsZero() && now.Sub(watch.upSince[target]) >= tsinFailoverStableFor && !watch.notified[target]:
			watch.notified[target] = true
			s.telegramReports.TSinTunnel(context.WithoutCancel(ctx), "T.Sin روی "+name+" دوباره کار می‌کند",
				"ساب پشتیبان را دستی روشن کرده‌ای و روشن مانده؛ برای برگشت به T.Sin در پنجرهٔ T.Sin خاموشش کن.")
		}
		if !on || !state.Forced {
			delete(watch.notified, target)
		}
	}
}
