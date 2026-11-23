package logger

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestJSONOutputAndLevels(t *testing.T) {
	var buf bytes.Buffer
	l := New(Config{Level: LevelWarn, Writers: []io.Writer{&buf}, JSON: true})

	l.Debug("hidden")
	l.Info("hidden too")
	l.Warn("careful", "chain", "base")
	l.Error("bad", "code", 7)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2:\n%s", len(lines), buf.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["msg"] != "careful" || rec["chain"] != "base" || rec["level"] != "WARN" {
		t.Errorf("record = %v", rec)
	}
}

func TestColorOutputContainsMessageAndAttrs(t *testing.T) {
	var buf bytes.Buffer
	l := New(Config{Level: LevelInfo, Writers: []io.Writer{&buf}})
	l.Info("hello", "k", "v")

	out := buf.String()
	for _, want := range []string{"hello", "k", "v"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q: %q", want, out)
		}
	}
}

func TestMultipleWritersAllReceive(t *testing.T) {
	var a, b bytes.Buffer
	New(Config{Level: LevelInfo, Writers: []io.Writer{&a, &b}, JSON: true}).Info("fan-out")
	if !strings.Contains(a.String(), "fan-out") || !strings.Contains(b.String(), "fan-out") {
		t.Errorf("a=%q b=%q", a.String(), b.String())
	}
}

func TestWithAddsContext(t *testing.T) {
	var buf bytes.Buffer
	l := New(Config{Level: LevelInfo, Writers: []io.Writer{&buf}, JSON: true}).With("service", "nora")
	l.Info("x")
	if !strings.Contains(buf.String(), `"service":"nora"`) {
		t.Errorf("output = %q", buf.String())
	}
}

func TestGlobalSetAndGet(t *testing.T) {
	var buf bytes.Buffer
	old := Get()
	t.Cleanup(func() { SetGlobal(old) })

	SetGlobal(New(Config{Level: LevelInfo, Writers: []io.Writer{&buf}, JSON: true}))
	Info("via global", "n", 1)
	Printf("formatted %d", 3)

	if !strings.Contains(buf.String(), "via global") || !strings.Contains(buf.String(), "formatted 3") {
		t.Errorf("output = %q", buf.String())
	}
}
