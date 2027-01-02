// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

// CopyOptions controls what store.Copy transfers from src to dst.
type CopyOptions struct {
	// Force permits copying into a destination database that already contains users, hosts, or
	// canonical config files. Existing users with the same username are skipped rather than failing.
	Force bool
	// SkipHistory omits state_history, notifications, and audit_log rows.
	SkipHistory bool
	// SkipPerfdata omits time-series perfdata points.
	SkipPerfdata bool
	// PerfdataFrom limits perfdata points to samples at or after this timestamp (zero = all).
	PerfdataFrom time.Time
}

// CopyReport summarizes the number of records copied by Copy.
type CopyReport struct {
	Dictionaries       int      `json:"dictionaries"`
	Users              int      `json:"users"`
	UsersSkipped       int      `json:"users_skipped,omitempty"`
	ConfigSnapshots    int      `json:"config_snapshots"`
	ConfigFiles        int      `json:"config_files"`
	ConfigRevisions    int      `json:"config_revisions"`
	Hosts              int      `json:"hosts"`
	Services           int      `json:"services"`
	Downtimes          int      `json:"downtimes"`
	ContactDowntimes   int      `json:"contact_downtimes"`
	RecurringDowntimes int      `json:"recurring_downtimes,omitempty"`
	Acknowledgements   int      `json:"acknowledgements"`
	Comments           int      `json:"comments"`
	Overrides          int      `json:"overrides"`
	StateHistory       int      `json:"state_history"`
	Notifications      int      `json:"notifications"`
	AuditEntries       int      `json:"audit_entries"`
	PerfdataPoints     int      `json:"perfdata_points"`
	HourlyRollups      int      `json:"hourly_rollups,omitempty"`
	DiscoveryRuns      int      `json:"discovery_runs"`
	SavedViews         int      `json:"saved_views"`
	SLADailyRollups    int      `json:"sla_daily_rollups"`
	ConfigDrafts       int      `json:"config_drafts"`
	CollectorRuns      int      `json:"collector_runs"`
	LeaderEpoch        int64    `json:"leader_epoch,omitempty"`
	SchedulerEpoch     int64    `json:"scheduler_epoch,omitempty"`
	Warnings           []string `json:"warnings,omitempty"`
}

const (
	copyPageSize            = 500
	copyPerfBatchSize       = 1000
	copyMaxListLimit        = 500
	copyMaxPerfQueryWindow  = 23 * time.Hour
	copyPerfQueryPointLimit = 1000
)

// Copy transfers persistent state, accounts, configuration, history, and performance data from
// src into dst across any two Store implementations (for example SQLite -> PostgreSQL, MySQL ->
// PostgreSQL, or PostgreSQL -> MongoDB). Stop running daemons before copying so both stores are
// quiescent.
func Copy(ctx context.Context, src, dst Store, opts CopyOptions) (CopyReport, error) {
	var rep CopyReport
	if src == nil || dst == nil {
		return rep, errors.New("source and destination stores are required")
	}
	if err := checkActiveLeases(ctx, "source", src, opts.Force, &rep); err != nil {
		return rep, err
	}
	if err := checkActiveLeases(ctx, "destination", dst, opts.Force, &rep); err != nil {
		return rep, err
	}
	if !opts.Force {
		if err := ensureEmptyDestination(ctx, dst); err != nil {
			return rep, err
		}
	}

	if err := copyDictionaries(ctx, src, dst, &rep); err != nil {
		return rep, fmt.Errorf("copy output dictionaries: %w", err)
	}
	if err := copyUsers(ctx, src, dst, opts.Force, &rep); err != nil {
		return rep, fmt.Errorf("copy users: %w", err)
	}
	if err := copyConfig(ctx, src, dst, &rep); err != nil {
		return rep, fmt.Errorf("copy configuration: %w", err)
	}
	snap, err := copyRetention(ctx, src, dst, &rep)
	if err != nil {
		return rep, fmt.Errorf("copy runtime state: %w", err)
	}
	if err := copyCoordinationState(ctx, src, dst, snap, &rep); err != nil {
		return rep, fmt.Errorf("copy HA coordination state: %w", err)
	}
	if !opts.SkipHistory {
		if err := copyHistory(ctx, src, dst, &rep); err != nil {
			return rep, fmt.Errorf("copy history: %w", err)
		}
	}
	if !opts.SkipPerfdata {
		if err := copyPerfdata(ctx, src, dst, snap, opts.PerfdataFrom, &rep); err != nil {
			return rep, fmt.Errorf("copy perfdata: %w", err)
		}
	}
	if err := copyDiscovery(ctx, src, dst, &rep); err != nil {
		return rep, fmt.Errorf("copy discovery runs: %w", err)
	}
	if err := copySavedViews(ctx, src, dst, &rep); err != nil {
		return rep, fmt.Errorf("copy saved views: %w", err)
	}
	if err := copyEnterpriseLots(ctx, src, dst, &rep); err != nil {
		return rep, fmt.Errorf("copy enterprise data: %w", err)
	}
	return rep, nil
}

func checkActiveLeases(ctx context.Context, role string, st Store, force bool, rep *CopyReport) error {
	ll, ok := st.(LeaseLister)
	if !ok {
		return nil
	}
	active, err := ll.ListActiveLeases(ctx)
	if err != nil {
		return fmt.Errorf("check %s active leases: %w", role, err)
	}
	if len(active) == 0 {
		return nil
	}
	msg := fmt.Sprintf("%s database has %d active HA lease(s) (e.g. %s held by %s)", role, len(active), active[0].Key, active[0].Holder)
	if !force {
		return fmt.Errorf("%w: %s; stop running daemons before copying or pass --force", ErrConflict, msg)
	}
	warn := msg + "; proceeding because --force was set"
	rep.Warnings = append(rep.Warnings, warn)
	slog.Warn("store copy detected active HA leases", "role", role, "count", len(active), "sample_key", active[0].Key, "sample_holder", active[0].Holder)
	return nil
}

func copyCoordinationState(ctx context.Context, src, dst Store, snap domain.RetentionSnapshot, rep *CopyReport) error {
	leaderEpoch, schedEpoch, err := src.MaxFencingEpochs(ctx)
	if err != nil {
		return fmt.Errorf("read source fencing epochs: %w", err)
	}
	schedNames := make(map[string]struct{})
	for _, h := range snap.Hosts {
		if h.SchedulerName != "" {
			schedNames[h.SchedulerName] = struct{}{}
		}
	}
	for _, s := range snap.Services {
		if s.SchedulerName != "" {
			schedNames[s.SchedulerName] = struct{}{}
		}
	}
	if daemons, err := src.ListDaemons(ctx); err == nil {
		for _, d := range daemons {
			if d.Role == domain.RoleScheduler && d.Name != "" {
				schedNames[d.Name] = struct{}{}
			}
		}
	}
	for name := range schedNames {
		cur, err := src.GetBrokCursor(ctx, name)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return fmt.Errorf("read brok cursor %s: %w", name, err)
		}
		if cur != nil {
			if err := dst.SaveBrokCursor(ctx, *cur); err != nil && !errors.Is(err, ErrStaleEpoch) {
				return fmt.Errorf("save brok cursor %s: %w", name, err)
			}
			if cur.SchedulerEpoch > schedEpoch {
				schedEpoch = cur.SchedulerEpoch
			}
		}
	}
	if leaderEpoch > 0 || schedEpoch > 0 {
		if adv, ok := dst.(FencingEpochAdvancer); ok {
			if err := adv.EnsureMinFencingEpochs(ctx, leaderEpoch, schedEpoch); err != nil {
				return fmt.Errorf("advance destination fencing epochs: %w", err)
			}
		} else {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("destination store does not support advancing minimum fencing epochs (source leader=%d scheduler=%d)", leaderEpoch, schedEpoch))
		}
	}
	rep.LeaderEpoch = leaderEpoch
	rep.SchedulerEpoch = schedEpoch
	return nil
}

func ensureEmptyDestination(ctx context.Context, dst Store) error {
	users, err := dst.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("check destination users: %w", err)
	}
	if users > 0 {
		return fmt.Errorf("%w: destination database already contains %d user(s); pass --force to merge into a non-empty database", ErrConflict, users)
	}
	hosts, err := dst.ListHosts(ctx, HostFilter{Limit: 1, OmitLongOutput: true})
	if err != nil {
		return fmt.Errorf("check destination hosts: %w", err)
	}
	if len(hosts) > 0 {
		return fmt.Errorf("%w: destination database already contains host state; pass --force to merge into a non-empty database", ErrConflict)
	}
	files, err := dst.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return fmt.Errorf("check destination config files: %w", err)
	}
	if len(files) > 0 {
		return fmt.Errorf("%w: destination database already contains %d canonical config file(s); pass --force to merge into a non-empty database", ErrConflict, len(files))
	}
	return nil
}

func copyDictionaries(ctx context.Context, src, dst Store, rep *CopyReport) error {
	dicts, err := src.ListOutputDictionaries(ctx)
	if err != nil {
		return err
	}
	for _, d := range dicts {
		if err := dst.SaveOutputDictionary(ctx, d); err != nil {
			return err
		}
		rep.Dictionaries++
	}
	return nil
}

func copyUsers(ctx context.Context, src, dst Store, force bool, rep *CopyReport) error {
	listed, err := src.ListUsers(ctx)
	if err != nil {
		return err
	}
	for _, item := range listed {
		// ListUsers redacts PasswordHash in PostgreSQL; load the full user record by username.
		full, err := src.GetUserByUsername(ctx, item.Username)
		if err != nil {
			return err
		}
		var created *User
		if full.AuthSource == "oidc" && full.OIDCIssuer != "" && full.OIDCSubject != "" {
			created, err = dst.CreateOIDCUser(ctx, *full, full.OIDCIssuer, full.OIDCSubject)
		} else {
			created, err = dst.CreateUser(ctx, *full)
		}
		if err != nil {
			if force && errors.Is(err, ErrConflict) {
				rep.UsersSkipped++
				continue
			}
			return err
		}
		if full.ContactName != "" && created != nil && created.ContactName != full.ContactName {
			if _, err := dst.SetUserContactName(ctx, created.ID, full.ContactName); err != nil {
				return err
			}
		}
		if full.CanManageConfig && created != nil && !created.CanManageConfig {
			if _, err := dst.SetUserCanManageConfig(ctx, created.ID, true); err != nil {
				return err
			}
		}
		if created != nil && full.TokenVersion > created.TokenVersion {
			if setter, ok := dst.(UserTokenVersionSetter); ok {
				if err := setter.SetUserTokenVersion(ctx, created.ID, full.TokenVersion); err != nil {
					return err
				}
			} else {
				for v := created.TokenVersion; v < full.TokenVersion; v++ {
					if err := dst.BumpUserTokenVersion(ctx, created.ID); err != nil {
						return err
					}
				}
			}
		}
		rep.Users++
	}
	return nil
}

func copyConfig(ctx context.Context, src, dst Store, rep *CopyReport) error {
	if snap, err := src.LatestConfigSnapshot(ctx); err != nil {
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	} else if snap != nil {
		if err := dst.SaveConfigSnapshot(ctx, *snap); err != nil {
			return err
		}
		rep.ConfigSnapshots++
	}

	files, err := src.ListCanonicalConfigFiles(ctx)
	if err != nil {
		return err
	}
	for _, f := range files {
		if _, err := dst.PutCanonicalConfigFile(ctx, f, ""); err != nil {
			return err
		}
		rep.ConfigFiles++
	}

	revs, err := src.ListConfigRevisions(ctx, "", copyMaxListLimit)
	if err != nil {
		return err
	}
	if len(revs) >= copyMaxListLimit {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("config_revisions reached list cap (%d); older revisions may have been truncated", copyMaxListLimit))
	}
	// ListConfigRevisions returns newest-first; replay oldest-first to preserve order.
	slices.Reverse(revs)
	for _, r := range revs {
		r.ID = 0
		if _, err := dst.SaveConfigRevision(ctx, r); err != nil {
			return err
		}
		rep.ConfigRevisions++
	}
	return nil
}

func copyRetention(ctx context.Context, src, dst Store, rep *CopyReport) (domain.RetentionSnapshot, error) {
	snap, err := src.LoadRetention(ctx, nil)
	if err != nil {
		return snap, err
	}
	for _, h := range snap.Hosts {
		if err := dst.UpsertHostStatus(ctx, h); err != nil {
			return snap, err
		}
		rep.Hosts++
	}
	for _, s := range snap.Services {
		if err := dst.UpsertServiceStatus(ctx, s); err != nil {
			return snap, err
		}
		rep.Services++
	}
	for _, d := range snap.Downtimes {
		if err := dst.UpsertDowntime(ctx, d); err != nil {
			return snap, err
		}
		rep.Downtimes++
	}
	for _, d := range snap.ContactDowntimes {
		if err := dst.UpsertContactDowntime(ctx, d); err != nil {
			return snap, err
		}
		rep.ContactDowntimes++
	}
	for _, a := range snap.Acknowledgements {
		if err := dst.UpsertAcknowledgement(ctx, a); err != nil {
			return snap, err
		}
		rep.Acknowledgements++
	}
	for _, c := range snap.Comments {
		if err := dst.UpsertComment(ctx, c); err != nil {
			return snap, err
		}
		rep.Comments++
	}
	for _, o := range snap.Overrides {
		if err := dst.UpsertRuntimeOverride(ctx, o); err != nil {
			return snap, err
		}
		rep.Overrides++
	}
	return snap, nil
}

func copyHistory(ctx context.Context, src, dst Store, rep *CopyReport) error {
	if err := src.EachStateChange(ctx, HistoryFilter{}, func(e *domain.StateHistoryEntry) error {
		entry := *e
		entry.ID = 0
		if err := dst.AppendStateHistory(ctx, entry); err != nil {
			return err
		}
		rep.StateHistory++
		return nil
	}); err != nil {
		return err
	}

	// Stream notifications page-by-page in bounded memory (never buffering the entire log in RAM).
	if err := streamKeyset(ctx, src.ListNotificationsKeyset, func(page []NotificationLogEntry) error {
		slices.Reverse(page)
		for _, n := range page {
			n.ID = 0
			if err := dst.AppendNotification(ctx, n); err != nil {
				return err
			}
			rep.Notifications++
		}
		return nil
	}); err != nil {
		return err
	}

	// Stream audit_log page-by-page, preserving historical OccurredAt timestamps when supported.
	auditWriter, hasAuditWriter := dst.(AuditEntryWriter)
	if err := streamKeyset(ctx, src.ListAuditKeyset, func(page []domain.AuditEntry) error {
		slices.Reverse(page)
		for _, a := range page {
			a.ID = 0
			if hasAuditWriter {
				if err := auditWriter.PutAuditEntry(ctx, a); err != nil {
					return err
				}
			} else if err := dst.AppendAudit(ctx, a.Actor, a.Action, a.Target, a.Details); err != nil {
				return err
			}
			rep.AuditEntries++
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func streamKeyset[T any](ctx context.Context, list func(context.Context, HistoryFilter) ([]T, string, error), fn func([]T) error) error {
	var cursor string
	for {
		page, next, err := list(ctx, HistoryFilter{Limit: copyPageSize, Cursor: cursor})
		if err != nil {
			return err
		}
		if len(page) > 0 {
			if err := fn(page); err != nil {
				return err
			}
		}
		if next == "" || len(page) == 0 {
			return nil
		}
		cursor = next
	}
}

func copyPerfdata(ctx context.Context, src, dst Store, snap domain.RetentionSnapshot, from time.Time, rep *CopyReport) error {
	now := time.Now().UTC()
	if from.IsZero() {
		from = now.AddDate(-1, 0, 0)
	}
	to := now.Add(time.Minute)

	rawReader, hasRawReader := src.(RawPerfdataReader)
	srcHourly, srcHasHourly := src.(HourlyPerfdataCopier)
	dstHourly, dstHasHourly := dst.(HourlyPerfdataCopier)
	downsampledWarned := false

	copyObject := func(hostName, serviceDesc string) error {
		metrics, err := src.ListPerfdataMetrics(ctx, hostName, serviceDesc)
		if err != nil {
			return err
		}
		for _, metric := range metrics {
			if hasRawReader {
				if err := rawReader.EachRawPerfdata(ctx, hostName, serviceDesc, metric, from, to, func(batch []domain.PerfdataPoint) error {
					for i := 0; i < len(batch); i += copyPerfBatchSize {
						end := min(i+copyPerfBatchSize, len(batch))
						if err := dst.InsertPerfdata(ctx, batch[i:end]); err != nil {
							return err
						}
						rep.PerfdataPoints += end - i
					}
					return nil
				}); err != nil {
					return err
				}
			} else {
				// Fallback for stores without RawPerfdataReader: chunk into <=23h windows so
				// QueryPerfdata never substitutes >24h hourly rollups into raw perfdata_points.
				for wStart := from; wStart.Before(to); {
					wEnd := wStart.Add(copyMaxPerfQueryWindow)
					if wEnd.After(to) {
						wEnd = to
					}
					pts, err := src.QueryPerfdata(ctx, PerfdataQuery{
						HostName:    hostName,
						ServiceDesc: serviceDesc,
						Metric:      metric,
						From:        wStart,
						To:          wEnd,
						MaxPoints:   copyPerfQueryPointLimit,
					})
					if err != nil {
						return err
					}
					if len(pts) >= copyPerfQueryPointLimit && !downsampledWarned {
						downsampledWarned = true
						rep.Warnings = append(rep.Warnings, "perfdata fallback hit 1000-point window cap; some dense raw series may be downsampled")
					}
					for i := 0; i < len(pts); i += copyPerfBatchSize {
						end := min(i+copyPerfBatchSize, len(pts))
						if err := dst.InsertPerfdata(ctx, pts[i:end]); err != nil {
							return err
						}
						rep.PerfdataPoints += end - i
					}
					wStart = wEnd.Add(time.Nanosecond)
				}
			}

			if srcHasHourly && dstHasHourly {
				if err := srcHourly.EachHourlyPerfdata(ctx, hostName, serviceDesc, metric, from, to, func(batch []HourlyPerfdataBucket) error {
					if err := dstHourly.UpsertHourlyPerfdata(ctx, batch); err != nil {
						return err
					}
					rep.HourlyRollups += len(batch)
					return nil
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}

	for _, h := range snap.Hosts {
		if err := copyObject(h.Name, ""); err != nil {
			return err
		}
	}
	for _, s := range snap.Services {
		if err := copyObject(s.HostName, s.Description); err != nil {
			return err
		}
	}
	return nil
}

func copyDiscovery(ctx context.Context, src, dst Store, rep *CopyReport) error {
	runs, err := src.ListDiscoveryRuns(ctx, copyMaxListLimit)
	if err != nil {
		return err
	}
	if len(runs) >= copyMaxListLimit {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("discovery_runs reached list cap (%d); older runs may have been truncated", copyMaxListLimit))
	}
	slices.Reverse(runs)
	for _, r := range runs {
		if err := dst.SaveDiscoveryRun(ctx, r); err != nil {
			return err
		}
		rep.DiscoveryRuns++
	}
	return nil
}

func copySavedViews(ctx context.Context, src, dst Store, rep *CopyReport) error {
	views, err := src.ListSavedViews(ctx, "", true)
	if err != nil {
		return err
	}
	for _, v := range views {
		if _, err := dst.SaveSavedView(ctx, v); err != nil {
			return err
		}
		rep.SavedViews++
	}
	return nil
}

func copyEnterpriseLots(ctx context.Context, src, dst Store, rep *CopyReport) error {
	rollups, err := src.ListSLADailyRollups(ctx, "", "", time.Time{}, time.Time{})
	if err != nil {
		return err
	}
	if len(rollups) > 0 {
		if err := dst.UpsertSLADailyRollups(ctx, rollups); err != nil {
			return err
		}
		rep.SLADailyRollups = len(rollups)
	}
	drafts, err := src.ListConfigDrafts(ctx, "", "")
	if err != nil {
		return err
	}
	for _, d := range drafts {
		if _, err := dst.SaveConfigDraft(ctx, d); err != nil {
			return err
		}
		rep.ConfigDrafts++
	}
	cRuns, err := src.ListCollectorRuns(ctx, "", copyMaxListLimit)
	if err != nil {
		return err
	}
	if len(cRuns) >= copyMaxListLimit {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("collector_runs reached list cap (%d); older runs may have been truncated", copyMaxListLimit))
	}
	slices.Reverse(cRuns)
	for _, r := range cRuns {
		if err := dst.SaveCollectorRun(ctx, r); err != nil {
			return err
		}
		rep.CollectorRuns++
	}
	recSchedules, err := src.ListRecurringDowntimes(ctx)
	if err != nil {
		return err
	}
	for _, r := range recSchedules {
		if err := dst.UpsertRecurringDowntime(ctx, r); err != nil {
			return err
		}
		rep.RecurringDowntimes++
	}
	return nil
}
