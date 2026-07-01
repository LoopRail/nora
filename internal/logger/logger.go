package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
)

// Level mirrors slog.Level for convenience.
type Level = slog.Level

const (
	LevelDebug Level = slog.LevelDebug
	LevelInfo  Level = slog.LevelInfo
	LevelWarn  Level = slog.LevelWarn
	LevelError Level = slog.LevelError
)

// Config holds logger configuration.
type Config struct {
	Level     Level       // minimum log level
	Writers   []io.Writer // outputs; if empty, defaults to os.Stdout
	AddSource bool        // include source file:line
	JSON      bool        // json vs text format
}

// DefaultConfig returns a sensible default configuration.
func DefaultConfig() Config {
	return Config{
		Level:     LevelInfo,
		Writers:   []io.Writer{os.Stdout},
		AddSource: false,
		JSON:      false,
	}
}

// Logger wraps slog.Logger with a mutex-safe writer list.
type Logger struct {
	mu     sync.RWMutex
	slog   *slog.Logger
	config Config
}

var (
	globalMu sync.RWMutex
	global   *Logger
)

func init() {
	SetGlobal(New(DefaultConfig()))
}

// New creates a Logger from a Config.
func New(cfg Config) *Logger {
	writers := cfg.Writers
	if len(writers) == 0 {
		writers = []io.Writer{os.Stdout}
	}

	var w io.Writer
	if len(writers) == 1 {
		w = writers[0]
	} else {
		w = io.MultiWriter(writers...)
	}

	var handler slog.Handler
	opts := &slog.HandlerOptions{
		Level:     cfg.Level,
		AddSource: cfg.AddSource,
	}
	if cfg.JSON {
		handler = slog.NewJSONHandler(w, opts)
	} else {
		handler = slog.NewTextHandler(w, opts)
	}

	return &Logger{
		slog:   slog.New(handler),
		config: cfg,
	}
}

// SetGlobal replaces the global logger.
func SetGlobal(l *Logger) {
	globalMu.Lock()
	defer globalMu.Unlock()
	global = l
}

// Get returns the global logger instance.
func Get() *Logger {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

// ---------------------------------------------------------------------------
// Structured helpers (using slog)
// ---------------------------------------------------------------------------

func (l *Logger) Debug(msg string, args ...any) { l.slog.Debug(msg, args...) }
func (l *Logger) Info(msg string, args ...any)  { l.slog.Info(msg, args...) }
func (l *Logger) Warn(msg string, args ...any)  { l.slog.Warn(msg, args...) }
func (l *Logger) Error(msg string, args ...any) { l.slog.Error(msg, args...) }

func (l *Logger) DebugContext(ctx context.Context, msg string, args ...any) {
	l.slog.DebugContext(ctx, msg, args...)
}
func (l *Logger) InfoContext(ctx context.Context, msg string, args ...any) {
	l.slog.InfoContext(ctx, msg, args...)
}
func (l *Logger) WarnContext(ctx context.Context, msg string, args ...any) {
	l.slog.WarnContext(ctx, msg, args...)
}
func (l *Logger) ErrorContext(ctx context.Context, msg string, args ...any) {
	l.slog.ErrorContext(ctx, msg, args...)
}

// With returns a Logger that includes the given attributes in each output.
func (l *Logger) With(args ...any) *Logger {
	return &Logger{slog: l.slog.With(args...), config: l.config}
}

// ---------------------------------------------------------------------------
// Convenience wrappers on the global logger
// ---------------------------------------------------------------------------

func Debug(msg string, args ...any)                 { Get().Debug(msg, args...) }
func Info(msg string, args ...any)                  { Get().Info(msg, args...) }
func Warn(msg string, args ...any)                  { Get().Warn(msg, args...) }
func Error(msg string, args ...any)                 { Get().Error(msg, args...) }
func DebugContext(ctx context.Context, msg string, args ...any) { Get().DebugContext(ctx, msg, args...) }
func InfoContext(ctx context.Context, msg string, args ...any)  { Get().InfoContext(ctx, msg, args...) }
func WarnContext(ctx context.Context, msg string, args ...any)  { Get().WarnContext(ctx, msg, args...) }
func ErrorContext(ctx context.Context, msg string, args ...any) { Get().ErrorContext(ctx, msg, args...) }

// ---------------------------------------------------------------------------
// Legacy-style printf helpers (easy drop-in replacement for log.Printf)
// ---------------------------------------------------------------------------

func (l *Logger) Printf(format string, v ...any) {
	l.slog.Info(fmt.Sprintf(format, v...))
}

func Printf(format string, v ...any) {
	Get().Printf(format, v...)
}
