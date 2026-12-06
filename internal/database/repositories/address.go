package repositories

import "strings"

// NormalizeAddress lowercases and trims an EVM address for storage and lookup.
func NormalizeAddress(address string) string {
	return strings.ToLower(strings.TrimSpace(address))
}
