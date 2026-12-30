package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type writeCloserStub struct {
	bytes.Buffer
	closed bool
}

func (s *writeCloserStub) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("write on closed writer")
	}
	return s.Buffer.Write(p)
}

func (s *writeCloserStub) Close() error {
	s.closed = true
	return nil
}

func TestResolveLogOutput(t *testing.T) {
	t.Run("default to file when empty", func(t *testing.T) {
		t.Setenv("DMS_LOG_OUTPUT", "")
		got, err := resolveLogOutput("")
		if err != nil || got != LogOutputFile {
			t.Fatalf("got (%q, %v), want (%q, nil)", got, err, LogOutputFile)
		}
	})

	t.Run("blank env falls back to yaml", func(t *testing.T) {
		t.Setenv("DMS_LOG_OUTPUT", "   ")
		got, err := resolveLogOutput(" Both ")
		if err != nil || got != LogOutputBoth {
			t.Fatalf("got (%q, %v), want (%q, nil)", got, err, LogOutputBoth)
		}
	})

	t.Run("env overrides yaml case-insensitively", func(t *testing.T) {
		t.Setenv("DMS_LOG_OUTPUT", "STDOUT")
		got, err := resolveLogOutput("file")
		if err != nil || got != LogOutputStdout {
			t.Fatalf("got (%q, %v), want (%q, nil)", got, err, LogOutputStdout)
		}
	})

	t.Run("invalid yaml value returns error", func(t *testing.T) {
		t.Setenv("DMS_LOG_OUTPUT", "")
		if _, err := resolveLogOutput("console"); err == nil {
			t.Fatalf("expected error for invalid output mode")
		}
	})

	t.Run("invalid env value overrides valid yaml and returns error", func(t *testing.T) {
		t.Setenv("DMS_LOG_OUTPUT", "stderr")
		if _, err := resolveLogOutput("file"); err == nil {
			t.Fatalf("expected error for invalid env output mode")
		}
	})
}

func TestNewLogWriter(t *testing.T) {
	t.Run("file mode writes only to file", func(t *testing.T) {
		var buf bytes.Buffer
		dir := t.TempDir()
		w, closeFn, err := newLogWriter(LogOutputFile, dir, "dms.log", 10, 1, &buf)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if _, err := w.Write([]byte("hello file\n")); err != nil {
			t.Fatalf("write failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("close failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("second close failed: %v", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("expected stdout buffer to be empty, got %q", buf.String())
		}
		data, err := os.ReadFile(filepath.Join(dir, "dms.log"))
		if err != nil {
			t.Fatalf("read log file failed: %v", err)
		}
		if !strings.Contains(string(data), "hello file") {
			t.Fatalf("expected log in file, got %q", string(data))
		}
	})

	t.Run("stdout mode writes only to stdout and does not create dir", func(t *testing.T) {
		buf := &writeCloserStub{}
		nonExistentDir := filepath.Join(t.TempDir(), "should-not-exist")
		w, closeFn, err := newLogWriter(LogOutputStdout, nonExistentDir, "dms.log", 10, 1, buf)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if _, err := w.Write([]byte("hello stdout\n")); err != nil {
			t.Fatalf("write failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("close failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("second close failed: %v", err)
		}
		if buf.closed {
			t.Fatalf("expected stdout writer not to be closed")
		}
		if !strings.Contains(buf.String(), "hello stdout") {
			t.Fatalf("stdout buffer missing log: %q", buf.String())
		}
		if _, err := os.Stat(nonExistentDir); !os.IsNotExist(err) {
			t.Fatalf("expected dir not to exist, stat err=%v", err)
		}
	})

	t.Run("both mode writes to stdout and file and close is safe", func(t *testing.T) {
		buf := &writeCloserStub{}
		dir := t.TempDir()
		w, closeFn, err := newLogWriter(LogOutputBoth, dir, "dms.log", 10, 1, buf)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if _, err := w.Write([]byte("hello both\n")); err != nil {
			t.Fatalf("write failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("close failed: %v", err)
		}
		if err := closeFn(); err != nil {
			t.Fatalf("second close failed: %v", err)
		}
		if buf.closed {
			t.Fatalf("expected stdout writer not to be closed")
		}
		if _, err := buf.Write([]byte("still writable\n")); err != nil {
			t.Fatalf("stdout writer should remain usable after close: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "dms.log"))
		if err != nil {
			t.Fatalf("read log file failed: %v", err)
		}
		if !strings.Contains(buf.String(), "hello both") || !strings.Contains(string(data), "hello both") {
			t.Fatalf("expected log in both stdout (%q) and file (%q)", buf.String(), string(data))
		}
	})

	t.Run("invalid mode returns error", func(t *testing.T) {
		var buf bytes.Buffer
		if _, _, err := newLogWriter("invalid", t.TempDir(), "dms.log", 10, 1, &buf); err == nil {
			t.Fatalf("expected error for invalid mode")
		}
	})
}
