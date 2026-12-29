package store

import (
	"fmt"
	"strings"
	"time"
)

func tokenExpiryTime(unixSec int64) *time.Time {
	if unixSec <= 0 {
		return nil
	}
	t := time.Unix(unixSec, 0).UTC()
	return &t
}

func normalizeAutoMode(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", AutoModeInherit:
		return AutoModeInherit, nil
	case AutoModeOn, AutoModeOff:
		return v, nil
	default:
		return "", fmt.Errorf("%w: automation mode must be inherit, on, or off", ErrInvalidInput)
	}
}

func normalizeThresholdDir(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "gte", "lte":
		return v, nil
	default:
		return "", fmt.Errorf("%w: auto_reset_threshold_dir must be empty, gte, or lte", ErrInvalidInput)
	}
}
