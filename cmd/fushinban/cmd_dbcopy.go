// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/database"
)

func runDBCopy(args []string, logDefaults logFlags, stdout, stderr io.Writer) error {
	fs := newFlagSet("db-copy", stderr)
	logCfg := addLogFlags(fs, logDefaults.Format, logDefaults.Level)
	fromURL := fs.String("from", envStr("FUSHINBAN_FROM_DATABASE_URL", ""), "source database URL (required; "+databaseURLUsage+")")
	toURL := fs.String("to", envStr("FUSHINBAN_TO_DATABASE_URL", ""), "destination database URL (required; "+databaseURLUsage+")")
	force := fs.Bool("force", false, "allow copying into a non-empty destination database")
	skipHistory := fs.Bool("skip-history", false, "do not copy state history, notifications, or audit logs")
	skipPerfdata := fs.Bool("skip-perfdata", false, "do not copy performance data samples")
	jsonOut := fs.Bool("json", false, "print copy summary as JSON")

	if handled, err := parseFlagsNoPositional(fs, args, stderr); err != nil {
		return err
	} else if handled {
		return nil
	}

	srcRaw := strings.TrimSpace(*fromURL)
	dstRaw := strings.TrimSpace(*toURL)
	if srcRaw == "" || dstRaw == "" {
		return newUsageError("--from <source-url> and --to <destination-url> are required")
	}
	if srcRaw == dstRaw {
		return newUsageError("--from and --to must name different databases")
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
	applyRuntimeMemLimit(logger)

	ctx, cancel := signalContext()
	defer cancel()

	src, err := openDatabase(ctx, srcRaw, database.Options{AutoMigrate: false}, false, logger)
	if err != nil {
		return fmt.Errorf("open source database: %w", err)
	}
	defer src.Close()

	dst, err := openDatabase(ctx, dstRaw, database.Options{AutoMigrate: true}, false, logger)
	if err != nil {
		return fmt.Errorf("open destination database: %w", err)
	}
	defer dst.Close()

	rep, err := store.Copy(ctx, src, dst, store.CopyOptions{
		Force:        *force,
		SkipHistory:  *skipHistory,
		SkipPerfdata: *skipPerfdata,
	})
	if err != nil {
		return err
	}

	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	fmt.Fprintf(stdout, "Database copy complete: users=%d (skipped=%d) hosts=%d services=%d downtimes=%d contact_downtimes=%d acks=%d comments=%d overrides=%d config_files=%d revisions=%d history=%d notifications=%d audit=%d perfdata=%d hourly_rollups=%d discovery=%d dicts=%d saved_views=%d sla_daily_rollups=%d config_drafts=%d collector_runs=%d\n",
		rep.Users, rep.UsersSkipped, rep.Hosts, rep.Services, rep.Downtimes, rep.ContactDowntimes,
		rep.Acknowledgements, rep.Comments, rep.Overrides, rep.ConfigFiles, rep.ConfigRevisions,
		rep.StateHistory, rep.Notifications, rep.AuditEntries, rep.PerfdataPoints, rep.HourlyRollups,
		rep.DiscoveryRuns, rep.Dictionaries, rep.SavedViews, rep.SLADailyRollups, rep.ConfigDrafts,
		rep.CollectorRuns)
	for _, w := range rep.Warnings {
		fmt.Fprintf(stderr, "WARNING: %s\n", w)
	}
	return nil
}
