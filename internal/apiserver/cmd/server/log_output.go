package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	rotate "gopkg.in/natefinch/lumberjack.v2"
)

const (
	LogOutputFile   = "file"
	LogOutputStdout = "stdout"
	LogOutputBoth   = "both"

	envDMSLogOutput = "DMS_LOG_OUTPUT"
)

func resolveLogOutput(cfgOutput string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(envDMSLogOutput))
	if raw == "" {
		raw = strings.TrimSpace(cfgOutput)
	}
	if raw == "" {
		return LogOutputFile, nil
	}

	mode := strings.ToLower(raw)
	switch mode {
	case LogOutputFile, LogOutputStdout, LogOutputBoth:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid log output mode %q: must be one of %s, %s, %s", raw, LogOutputFile, LogOutputStdout, LogOutputBoth)
	}
}

func newRotateLogger(logPath, fileName string, maxSizeMB, maxBackups int) *rotate.Logger {
	return &rotate.Logger{
		Filename:   filepath.Join(logPath, fileName),
		MaxSize:    maxSizeMB,
		MaxBackups: maxBackups,
		LocalTime:  true,
	}
}

func newLogWriter(mode, logPath, fileName string, maxSizeMB, maxBackups int, stdout io.Writer) (io.Writer, func() error, error) {
	if stdout == nil {
		stdout = os.Stdout
	}
	noopClose := func() error { return nil }

	switch mode {
	case LogOutputStdout:
		return stdout, noopClose, nil
	case LogOutputFile:
		fileLogger := newRotateLogger(logPath, fileName, maxSizeMB, maxBackups)
		return fileLogger, fileLogger.Close, nil
	case LogOutputBoth:
		fileLogger := newRotateLogger(logPath, fileName, maxSizeMB, maxBackups)
		return io.MultiWriter(stdout, fileLogger), fileLogger.Close, nil
	default:
		return nil, nil, fmt.Errorf("invalid log output mode %q: must be one of %s, %s, %s", mode, LogOutputFile, LogOutputStdout, LogOutputBoth)
	}
}
