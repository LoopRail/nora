package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"
)

type Level = slog.Level

const (
	LevelDebug Level = slog.LevelDebug
	LevelInfo  Level = slog.LevelInfo
	LevelWarn  Level = slog.LevelWarn
	LevelError Level = slog.LevelError
)

const (
	colorReset  = "\033[0m"
	colorGray   = "\033[90m"
	colorCyan   = "\033[36m"
	colorYellow = "\033[33m"
	colorRed    = "\033[31m"
	colorBold   = "\033[1m"
)

type Config struct {
	Level     Level
	Writers   []io.Writer
	AddSource bool
	JSON      bool
}

func DefaultConfig() Config {
	return Config{
		Level:   LevelInfo,
		Writers: []io.Writer{os.Stdout},
	}
}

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
		handler = newColorHandler(w, opts)
	}

	return &Logger{
		slog:   slog.New(handler),
		config: cfg,
	}
}

type colorHandler struct {
	mu       sync.Mutex
	w        io.Writer
	minLevel slog.Level
}

func newColorHandler(w io.Writer, opts *slog.HandlerOptions) *colorHandler {
	min := slog.LevelInfo
	if opts != nil && opts.Level != nil {
		min = opts.Level.Level()
	}
	return &colorHandler{w: w, minLevel: min}
}

func (h *colorHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.minLevel
}

func (h *colorHandler) Handle(_ context.Context, r slog.Record) error {
	levelColor := colorCyan
	switch {
	case r.Level >= slog.LevelError:
		levelColor = colorRed + colorBold
	case r.Level >= slog.LevelWarn:
		levelColor = colorYellow + colorBold
	case r.Level < slog.LevelInfo:
		levelColor = colorGray
	}

	var b []byte
	b = append(b, "time="...)
	b = append(b, r.Time.Format(time.RFC3339Nano)...)
	b = append(b, " level="...)
	b = append(b, levelColor...)
	b = append(b, r.Level.String()...)
	b = append(b, colorReset...)
	b = append(b, " msg="...)
	b = append(b, r.Message...)
	b = append(b, ' ')

	r.Attrs(func(a slog.Attr) bool {
		b = append(b, a.Key...)
		b = append(b, '=')
		b = append(b, fmt.Sprintf("%v ", a.Value)...)
		return true
	})

	b = append(b, '\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := h.w.Write(b)
	return err
}

func (h *colorHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := &colorHandler{w: h.w, minLevel: h.minLevel}
	for _, a := range attrs {
		_ = a
	}
	return out
}

func (h *colorHandler) WithGroup(name string) slog.Handler {
	return &colorHandler{w: h.w, minLevel: h.minLevel}
}

func SetGlobal(l *Logger) {
	globalMu.Lock()
	defer globalMu.Unlock()
	global = l
}

func Get() *Logger {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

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

func (l *Logger) With(args ...any) *Logger {
	return &Logger{slog: l.slog.With(args...), config: l.config}
}

func Debug(msg string, args ...any) { Get().Debug(msg, args...) }
func Info(msg string, args ...any)  { Get().Info(msg, args...) }
func Warn(msg string, args ...any)  { Get().Warn(msg, args...) }
func Error(msg string, args ...any) { Get().Error(msg, args...) }
func DebugContext(ctx context.Context, msg string, args ...any) {
	Get().DebugContext(ctx, msg, args...)
}
func InfoContext(ctx context.Context, msg string, args ...any) { Get().InfoContext(ctx, msg, args...) }
func WarnContext(ctx context.Context, msg string, args ...any) { Get().WarnContext(ctx, msg, args...) }
func ErrorContext(ctx context.Context, msg string, args ...any) {
	Get().ErrorContext(ctx, msg, args...)
}

func (l *Logger) Printf(format string, v ...any) {
	l.slog.Info(fmt.Sprintf(format, v...))
}

func Printf(format string, v ...any) {
	Get().Printf(format, v...)
}
