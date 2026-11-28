package xrayconfig

import (
	"encoding/json"
	"testing"
)

func TestApplyTSinFailover(t *testing.T) {
	cfg := map[string]any{
		"outbounds": []any{
			map[string]any{"tag": "DIRECT", "protocol": "freedom"},
			map[string]any{"tag": "tsin-out-1082", "protocol": "socks"},
			map[string]any{"tag": "nord-de1", "protocol": "wireguard"},
		},
		"routing": map[string]any{"rules": []any{
			map[string]any{"inboundTag": []any{"tsin-germany"}, "outboundTag": "tsin-out-1082"},
			map[string]any{"inboundTag": []any{"nord-in"}, "outboundTag": "nord-de1"},
		}},
	}
	backups := []any{
		map[string]any{"tag": "sub-a", "protocol": "vless"},
		map[string]any{"tag": "x", "protocol": "freedom"},
		map[string]any{"tag": "sub-b", "protocol": "trojan"},
	}
	before, _ := json.Marshal(cfg)
	out := ApplyTSinFailover(cfg, backups)
	if after, _ := json.Marshal(cfg); string(after) != string(before) {
		t.Fatal("the stored config was changed")
	}

	tags := map[string]bool{}
	for _, outbound := range listOfMaps(out["outbounds"]) {
		tags[stringValue(outbound["tag"])] = true
	}
	if !tags["tsin-fb-0"] || !tags["tsin-fb-1"] || tags["tsin-fb-2"] || !tags["tsin-out-1082"] || !tags["nord-de1"] {
		t.Fatalf("outbounds = %v", tags)
	}
	rules := listOfMaps(mapValue(out["routing"])["rules"])
	if rules[0]["outboundTag"] != nil || stringValue(rules[0]["balancerTag"]) != TSinFailoverBalancer {
		t.Fatalf("country rule = %#v", rules[0])
	}
	if stringValue(rules[1]["outboundTag"]) != "nord-de1" {
		t.Fatalf("other rule changed: %#v", rules[1])
	}
	balancers := listOfMaps(mapValue(out["routing"])["balancers"])
	if len(balancers) != 1 || stringValue(balancers[0]["tag"]) != TSinFailoverBalancer {
		t.Fatalf("balancers = %#v", balancers)
	}
	if observatory := mapValue(out["observatory"]); stringValue(interfaceSlice(observatory["subjectSelector"])[0]) != TSinFailoverPrefix {
		t.Fatalf("observatory = %#v", observatory)
	}

	// Building again from its own output adds nothing twice.
	again := ApplyTSinFailover(out, backups)
	if n := len(listOfMaps(again["outbounds"])); n != len(listOfMaps(out["outbounds"])) {
		t.Fatalf("second build has %d outbounds", n)
	}

	// No T.Sin route, or no usable backup: the config stays as it is.
	plain := map[string]any{"routing": map[string]any{"rules": []any{map[string]any{"outboundTag": "DIRECT"}}}}
	if got := ApplyTSinFailover(plain, backups); got["observatory"] != nil {
		t.Fatal("a config without T.Sin got the backup")
	}
	if got := ApplyTSinFailover(cfg, []any{map[string]any{"protocol": "freedom"}}); got["observatory"] != nil {
		t.Fatal("unusable backups were applied")
	}
}

func TestApplyTSinFailoverKeepsExistingObservatory(t *testing.T) {
	cfg := map[string]any{
		"observatory": map[string]any{"subjectSelector": []any{"nord-"}},
		"routing":     map[string]any{"rules": []any{map[string]any{"outboundTag": "tsin-out-1"}}},
	}
	out := ApplyTSinFailover(cfg, []any{map[string]any{"protocol": "vless"}})
	selectors := interfaceSlice(mapValue(out["observatory"])["subjectSelector"])
	if len(selectors) != 2 || stringValue(selectors[0]) != "nord-" || stringValue(selectors[1]) != TSinFailoverPrefix {
		t.Fatalf("selectors = %#v", selectors)
	}
}
