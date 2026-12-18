package main

import (
	"fmt"
	"log/slog"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// useCursorKeys seals every list cursor under Pagination.CursorKeys (ADR 0089 §3; the front key seals,
// every key opens). Staging and production refuse an empty keyring (config.Validate, and here too, so a
// caller that skipped it still fails closed); development and test run on a random key of the process
// with a WARN: their cursors die at a restart.
func useCursorKeys(cfg config.AppConfig) error {
	ring, err := cfg.Pagination.CursorKeyring()
	if err != nil {
		return err
	}
	if len(ring) == 0 {
		if cfg.ProductionLike() || !config.EphemeralMfaKeyAllowed(cfg.Env) {
			return config.ErrMissingCursorKeys
		}
		slog.Warn("LEADKART_PAGINATION__CURSOR_KEYS is not set: list cursors are sealed under a random key of this process and die at restart. Required in staging and production.")
		return nil
	}
	keys := make([]pagination.CursorKey, len(ring))
	for i, k := range ring {
		keys[i] = pagination.CursorKey{ID: k.ID, Key: k.Key}
	}
	if err := pagination.UseCursorKeys(keys); err != nil {
		return fmt.Errorf("cursor keys: %w", err)
	}
	return nil
}
