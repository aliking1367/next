package xrayconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// The T.Sin backup subscription keeps the countries working while T.Sin is
// down: the configs of a subscription the admin gives become outbounds on the
// T.Sin server, and every country's route leaves through them instead of the
// tunnel. Users' links do not change; only where their traffic leaves does.
//
// The switch is never written into a stored config. The node's config is
// built with it while it is on (ApplyTSinFailover), so turning it off is the
// next build without it and nothing can be left behind.

const (
	// TSinFailoverPrefix starts the tag of every backup outbound.
	TSinFailoverPrefix = "tsin-fb-"
	// TSinFailoverBalancer picks the fastest working backup outbound.
	TSinFailoverBalancer = "tsin-fb"
	// tsinFailoverProbeURL is what the observatory tries through each one.
	tsinFailoverProbeURL = "https://www.gstatic.com/generate_204"
)

// TSinFailoverTarget is the switch on one T.Sin server: since when it is on,
// and whether the admin turned it on by hand, in which case only the admin
// turns it off.
type TSinFailoverTarget struct {
	Since  int64  `json:"since"`
	Forced bool   `json:"forced"`
	Reason string `json:"reason,omitempty"`
}

// LoadTSinFailover returns the backup outbounds when the switch is on for
// target, and false when it is off, unset, or cannot be read: a failure here
// must never stop a node's config from being built.
func LoadTSinFailover(ctx context.Context, db *sql.DB, target string) ([]any, bool) {
	if db == nil || target == "" {
		return nil, false
	}
	var outbounds, state sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT outbounds, state FROM tsin_failover WHERE id = 1`).Scan(&outbounds, &state); err != nil {
		return nil, false
	}
	targets := map[string]TSinFailoverTarget{}
	if err := json.Unmarshal([]byte(state.String), &targets); err != nil {
		return nil, false
	}
	if _, on := targets[target]; !on {
		return nil, false
	}
	var list []any
	if err := json.Unmarshal([]byte(outbounds.String), &list); err != nil || len(list) == 0 {
		return nil, false
	}
	return list, true
}

// ApplyTSinFailover returns a copy of cfg whose T.Sin country routes leave
// through the backup outbounds. Without a T.Sin route, or without a usable
// backup outbound, it returns cfg as it is.
func ApplyTSinFailover(cfg map[string]any, backups []any) map[string]any {
	out := deepCopyMap(cfg)
	routing := mapValue(out["routing"])
	if routing == nil {
		return cfg
	}
	rules := listOfMaps(routing["rules"])
	routed := 0
	for _, rule := range rules {
		if strings.HasPrefix(stringValue(rule["outboundTag"]), TSinOutboundPrefix) {
			routed++
		}
	}
	if routed == 0 {
		return cfg
	}

	outbounds := []any{}
	for _, outbound := range listOfMaps(out["outbounds"]) {
		if !strings.HasPrefix(stringValue(outbound["tag"]), TSinFailoverPrefix) {
			outbounds = append(outbounds, outbound)
		}
	}
	added := 0
	for _, item := range backups {
		backup := deepCopyMap(mapValue(item))
		switch strings.ToLower(stringValue(backup["protocol"])) {
		case "", "freedom", "blackhole", "dns", "loopback":
			continue
		}
		backup["tag"] = fmt.Sprintf("%s%d", TSinFailoverPrefix, added)
		outbounds = append(outbounds, backup)
		added++
	}
	if added == 0 {
		return cfg
	}
	out["outbounds"] = outbounds

	newRules := make([]any, 0, len(rules))
	for _, rule := range rules {
		if strings.HasPrefix(stringValue(rule["outboundTag"]), TSinOutboundPrefix) {
			delete(rule, "outboundTag")
			rule["balancerTag"] = TSinFailoverBalancer
		}
		newRules = append(newRules, rule)
	}
	routing["rules"] = newRules

	balancers := []any{}
	for _, balancer := range listOfMaps(routing["balancers"]) {
		if stringValue(balancer["tag"]) != TSinFailoverBalancer {
			balancers = append(balancers, balancer)
		}
	}
	balancers = append(balancers, map[string]any{
		"tag":         TSinFailoverBalancer,
		"selector":    []any{TSinFailoverPrefix},
		"strategy":    map[string]any{"type": "leastPing"},
		"fallbackTag": TSinFailoverPrefix + "0",
	})
	routing["balancers"] = balancers
	out["routing"] = routing

	// Xray runs one observatory; an existing one also watches the backups.
	if observatory := mapValue(out["observatory"]); len(observatory) > 0 {
		selectors := interfaceSlice(observatory["subjectSelector"])
		seen := false
		for _, selector := range selectors {
			if stringValue(selector) == TSinFailoverPrefix {
				seen = true
			}
		}
		if !seen {
			observatory["subjectSelector"] = append(selectors, TSinFailoverPrefix)
		}
		out["observatory"] = observatory
	} else {
		out["observatory"] = map[string]any{
			"subjectSelector":   []any{TSinFailoverPrefix},
			"probeUrl":          tsinFailoverProbeURL,
			"probeInterval":     "30s",
			"enableConcurrency": true,
		}
	}
	return out
}
