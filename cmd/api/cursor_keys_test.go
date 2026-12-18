package main

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/config"
)

func TestUseCursorKeys_OnlyDevelopmentAndTestRunWithoutAKeyring(t *testing.T) {
	t.Parallel()
	for _, env := range []string{config.EnvDevelopment, config.EnvTest} {
		cfg := config.Defaults()
		cfg.Env, cfg.Pagination.CursorKeys = env, ""
		if err := useCursorKeys(cfg); err != nil {
			t.Errorf("%s without keys: %v, want the process key", env, err)
		}
	}
	for _, env := range []string{config.EnvStaging, config.EnvProduction, "", "Production"} {
		cfg := config.Defaults()
		cfg.Env, cfg.Pagination.CursorKeys = env, ""
		if err := useCursorKeys(cfg); !errors.Is(err, config.ErrMissingCursorKeys) {
			t.Errorf("%q without keys: %v, want ErrMissingCursorKeys", env, err)
		}
	}
}
