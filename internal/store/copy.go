// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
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
	Dictionaries     int `json:"dictionaries"`
	Users            int `json:"users"`
	UsersSkipped     int `json:"users_skipped,omitempty"`
	ConfigSnapshots  int `json:"config_snapshots"`
	ConfigFiles      int `json:"config_files"`
	ConfigRevisions  int `json:"config_revisions"`
	Hosts            int `json:"hosts"`
	Services         int `json:"services"`
	Downtimes        int `json:"downtimes"`
	ContactDowntimes int `json:"contact_downtimes"`
	Acknowledgements int `json:"acknowledgements"`
	Comments         int `json:"comments"`
	Overrides        int `json:"overrides"`
	StateHistory     int `json:"state_history"`
	Notifications    int `json:"notifications"`
	AuditEntries     int `json:"audit_entries"`
	PerfdataPoints   int `json:"perfdata_points"`
	DiscoveryRuns    int `json:"discovery_runs"`
	SavedViews       int `json:"saved_views"`
	SLADailyRollups  int `json:"sla_daily_rollups"`
	ConfigDrafts     int `json:"config_drafts"`
	CollectorRuns    int `json:"collector_runs"`
}

const (
	copyPageSize      = 500
	copyPerfBatchSize = 1000
	copyMaxRevisions  = 10000
	copyMaxDiscovery  = 1000
	copyMaxPerfPoints = 1_000_000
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

	revs, err := src.ListConfigRevisions(ctx, "", copyMaxRevisions)
	if err != nil {
		return err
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

	notifs, err := drainKeyset(ctx, src.ListNotificationsKeyset)
	if err != nil {
		return err
	}
	slices.Reverse(notifs)
	for _, n := range notifs {
		n.ID = 0
		if err := dst.AppendNotification(ctx, n); err != nil {
			return err
		}
		rep.Notifications++
	}

	audits, err := drainKeyset(ctx, src.ListAuditKeyset)
	if err != nil {
		return err
	}
	slices.Reverse(audits)
	for _, a := range audits {
		if err := dst.AppendAudit(ctx, a.Actor, a.Action, a.Target, a.Details); err != nil {
			return err
		}
		rep.AuditEntries++
	}
	return nil
}

func drainKeyset[T any](ctx context.Context, list func(context.Context, HistoryFilter) ([]T, string, error)) ([]T, error) {
	var (
		out    []T
		cursor string
	)
	for {
		page, next, err := list(ctx, HistoryFilter{Limit: copyPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if next == "" || len(page) == 0 {
			return out, nil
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
	copyObject := func(hostName, serviceDesc string) error {
		metrics, err := src.ListPerfdataMetrics(ctx, hostName, serviceDesc)
		if err != nil {
			return err
		}
		for _, metric := range metrics {
			pts, err := src.QueryPerfdata(ctx, PerfdataQuery{
				HostName:    hostName,
				ServiceDesc: serviceDesc,
				Metric:      metric,
				From:        from,
				To:          to,
				MaxPoints:   copyMaxPerfPoints,
			})
			if err != nil {
				return err
			}
			for i := 0; i < len(pts); i += copyPerfBatchSize {
				end := min(i+copyPerfBatchSize, len(pts))
				if err := dst.InsertPerfdata(ctx, pts[i:end]); err != nil {
					return err
				}
				rep.PerfdataPoints += end - i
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
	runs, err := src.ListDiscoveryRuns(ctx, copyMaxDiscovery)
	if err != nil {
		return err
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
	cRuns, err := src.ListCollectorRuns(ctx, "", 500)
	if err != nil {
		return err
	}
	slices.Reverse(cRuns)
	for _, r := range cRuns {
		if err := dst.SaveCollectorRun(ctx, r); err != nil {
			return err
		}
		rep.CollectorRuns++
	}
	return nil
}
