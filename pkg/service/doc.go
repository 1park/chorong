// Package service manages user-level background daemons and periodic scheduled
// jobs across launchd (macOS), systemd user units/timers (Linux), and cron
// (POSIX fallback).
//
// Core types and backends are tool-agnostic and interact with the host OS
// exclusively through injected Env, FS, and Runner interfaces so unit tests
// and dry-run previews never mutate the host system.
package service
