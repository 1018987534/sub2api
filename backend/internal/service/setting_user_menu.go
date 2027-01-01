package service

import (
	"encoding/json"
	"fmt"
	"sort"
)

const SettingKeyHiddenUserMenuItems = "hidden_user_menu_items"

var userMenuIDs = map[string]bool{
	"keys": true, "batch-image": true, "usage": true, "available-channels": true,
	"monitor": true, "subscriptions": true, "purchase": true, "orders": true,
	"redeem": true, "affiliate": true, "lottery": true, "balance-notifications": true,
	"feedback": true, "support": true, "image-studio": true, "mcp": true,
}

func NormalizeHiddenUserMenuItems(items []string) ([]string, error) {
	if len(items) > len(userMenuIDs) {
		return nil, fmt.Errorf("too many hidden user menu items")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, id := range items {
		if !userMenuIDs[id] {
			return nil, fmt.Errorf("unknown user menu ID: %s", id)
		}
		if !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	sort.Strings(out)
	return out, nil
}
func ParseHiddenUserMenuItems(raw string) []string {
	var items []string
	if json.Unmarshal([]byte(raw), &items) != nil {
		return []string{}
	}
	out, err := NormalizeHiddenUserMenuItems(items)
	if err != nil {
		return []string{}
	}
	return out
}
