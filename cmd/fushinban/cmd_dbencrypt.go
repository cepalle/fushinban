// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/cepalle/fushinban/internal/cryptobox"
	"github.com/cepalle/fushinban/internal/store/database"
)

type reencrypter interface {
	ReencryptAll(ctx context.Context) (int64, error)
}

func runDBEncrypt(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("db-encrypt", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	dbURL := fs.String("database-url", envStr("FUSHINBAN_DATABASE_URL", ""), "target database URL ("+databaseURLUsage+")")
	jsonOut := fs.Bool("json", false, "print encryption summary as JSON")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	target := strings.TrimSpace(*dbURL)
	if target == "" {
		return newUsageError("--database-url (or FUSHINBAN_DATABASE_URL) is required")
	}
	box, err := cryptobox.FromEnv()
	if err != nil {
		return fmt.Errorf("invalid encryption key: %w", err)
	}
	if !box.Enabled() {
		return newUsageError("%s must be set to a 32-byte hex or base64 key", cryptobox.EnvEncryptionKey)
	}

	logWriter := stdout
	if *jsonOut {
		logWriter = stderr
	}
	logger, err := buildLogger(logCfg.Format, logCfg.Level, logWriter)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	ctx, cancel := signalContext()
	defer cancel()

	st, err := openDatabase(ctx, target, database.Options{AutoMigrate: false, EncryptionBox: box}, false, logger)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer st.Close()

	re, ok := any(st).(reencrypter)
	if !ok {
		return fmt.Errorf("database backend does not support in-place re-encryption")
	}
	count, err := re.ReencryptAll(ctx)
	if err != nil {
		return fmt.Errorf("re-encrypt database: %w", err)
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"reencrypted": count})
	}
	fmt.Fprintf(stdout, "Database encryption complete: reencrypted=%d\n", count)
	return nil
}
