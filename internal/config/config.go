// Package config reads settings from the environment.
package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL string        // MORGAN_DATABASE_URL
	HTTPAddr    string        // MORGAN_HTTP_ADDR, default 127.0.0.1:8080
	MCPToken    string        // MORGAN_MCP_TOKEN; bearer token required on /mcp when set
	OwnerName   string        // MORGAN_OWNER_NAME; your name as banks print it, to spot own-account transfers
	EmlDir      string        // MORGAN_EML_DIR; local folder of .eml files for testing ingestion
	StaleAfter  time.Duration // MORGAN_STALE_AFTER, default 14 days: balance check older than this is "stale"
	Location    *time.Location

	GmailCredentials string        // MORGAN_GMAIL_CREDENTIALS, OAuth desktop client JSON
	GmailToken       string        // MORGAN_GMAIL_TOKEN, written by `morgan gmail-login`
	GmailQuery       string        // MORGAN_GMAIL_QUERY
	GmailPoll        time.Duration // MORGAN_GMAIL_POLL, default 5m
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL: os.Getenv("MORGAN_DATABASE_URL"),
		HTTPAddr:    getenv("MORGAN_HTTP_ADDR", "127.0.0.1:8080"),
		MCPToken:    os.Getenv("MORGAN_MCP_TOKEN"),
		// make passes quotes from .env through literally, so drop them.
		OwnerName:  strings.Trim(os.Getenv("MORGAN_OWNER_NAME"), `"'`),
		EmlDir:     os.Getenv("MORGAN_EML_DIR"),
		StaleAfter: 14 * 24 * time.Hour,

		GmailCredentials: getenv("MORGAN_GMAIL_CREDENTIALS", "secrets/gmail-client.json"),
		GmailToken:       getenv("MORGAN_GMAIL_TOKEN", "secrets/gmail-token.json"),
		GmailQuery:       os.Getenv("MORGAN_GMAIL_QUERY"),
		GmailPoll:        5 * time.Minute,
	}
	if v := os.Getenv("MORGAN_GMAIL_POLL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			return c, fmt.Errorf("MORGAN_GMAIL_POLL must be a duration of at least 1m, got %q", v)
		}
		c.GmailPoll = d
	}
	if v := os.Getenv("MORGAN_STALE_AFTER"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return c, fmt.Errorf("MORGAN_STALE_AFTER: %w", err)
		}
		c.StaleAfter = d
	}
	loc, err := time.LoadLocation(getenv("MORGAN_TZ", "Asia/Jakarta"))
	if err != nil {
		return c, fmt.Errorf("MORGAN_TZ: %w", err)
	}
	c.Location = loc
	return c, nil
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
