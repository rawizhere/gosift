package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

type slogAdapter struct {
	log   *slog.Logger
	token string
}

func (a slogAdapter) Debugf(format string, args ...any) {
	if !a.log.Enabled(context.Background(), slog.LevelDebug) {
		return
	}
	a.log.Debug(a.redact(fmt.Sprintf(format, args...)))
}

func (a slogAdapter) Errorf(format string, args ...any) {
	if !a.log.Enabled(context.Background(), slog.LevelError) {
		return
	}
	a.log.Error(a.redact(fmt.Sprintf(format, args...)))
}

func (a slogAdapter) redact(msg string) string {
	if a.token == "" {
		return msg
	}
	return strings.ReplaceAll(msg, a.token, "[REDACTED]")
}
