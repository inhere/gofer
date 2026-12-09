package core

import "github.com/inhere/gofer/internal/secret"

// guestSecretScan is the guest chat's secret scanner: rule names only, never the matched text.
func guestSecretScan(text string) []string { return secret.ScanRules(text) }
