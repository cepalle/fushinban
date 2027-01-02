// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"strconv"

	"github.com/cepalle/fushinban/internal/domain"
)

var errCSVWriteStopped = errors.New("csv stream write stopped")

func (s *Server) csvExportLimits() (batchSize, maxRows int) {
	batchSize = s.csvBatchSize
	if batchSize <= 0 {
		batchSize = defaultCSVExportBatchSize
	}
	maxRows = s.csvMaxRows
	if maxRows <= 0 {
		maxRows = defaultCSVExportMaxRows
	}
	return batchSize, maxRows
}

func (s *Server) handleExportHostsCSV(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	filter, err := parseHostListFilter(r.URL.Query(), scopeOf(r), true)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	filter.CompactExport = true
	role := currentRole(r)
	formatRow := func(h domain.HostStatus) []string {
		return FormatHostCSVRow(h, role)
	}
	if s.exportStreamStore != nil {
		streamCSVExportFromSnapshot(s, w, r, "fushinban-hosts.csv", HostCSVHeaders(),
			func(ctx context.Context, batchSize, maxRows int, onHeader func(bool) error, onBatch func([]domain.HostStatus) error) error {
				return s.exportStreamStore.StreamHostsExport(ctx, filter, batchSize, maxRows, onHeader, onBatch)
			},
			formatRow,
		)
		return
	}
	streamCSVExport(s, w, r, "fushinban-hosts.csv", HostCSVHeaders(),
		func(ctx context.Context, cursor string, limit int) ([]domain.HostStatus, string, error) {
			f := filter
			f.Cursor = cursor
			f.Limit = limit
			f.SkipCount = true
			items, nextCursor, _, err := s.store.ListHostsKeyset(ctx, f)
			return items, nextCursor, err
		},
		func(ctx context.Context, maxRows int) (bool, error) {
			if s.exportTruncProber != nil {
				return s.exportTruncProber.HasMoreHostsThan(ctx, filter, maxRows)
			}
			f := filter
			f.Limit = maxRows + 1
			f.SkipCount = true
			items, err := s.store.ListHosts(ctx, f)
			if err != nil {
				return false, err
			}
			return len(items) > maxRows, nil
		},
		formatRow,
	)
}

func (s *Server) handleExportServicesCSV(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	filter, err := parseServiceListFilter(r.URL.Query(), scopeOf(r), true)
	if err != nil {
		writeProblemReq(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	filter.CompactExport = true
	role := currentRole(r)
	formatRow := func(svc domain.ServiceStatus) []string {
		return FormatServiceCSVRow(svc, role)
	}
	if s.exportStreamStore != nil {
		streamCSVExportFromSnapshot(s, w, r, "fushinban-services.csv", ServiceCSVHeaders(),
			func(ctx context.Context, batchSize, maxRows int, onHeader func(bool) error, onBatch func([]domain.ServiceStatus) error) error {
				return s.exportStreamStore.StreamServicesExport(ctx, filter, batchSize, maxRows, onHeader, onBatch)
			},
			formatRow,
		)
		return
	}
	streamCSVExport(s, w, r, "fushinban-services.csv", ServiceCSVHeaders(),
		func(ctx context.Context, cursor string, limit int) ([]domain.ServiceStatus, string, error) {
			f := filter
			f.Cursor = cursor
			f.Limit = limit
			f.SkipCount = true
			items, nextCursor, _, err := s.store.ListServicesKeyset(ctx, f)
			return items, nextCursor, err
		},
		func(ctx context.Context, maxRows int) (bool, error) {
			if s.exportTruncProber != nil {
				return s.exportTruncProber.HasMoreServicesThan(ctx, filter, maxRows)
			}
			f := filter
			f.Limit = maxRows + 1
			f.SkipCount = true
			items, err := s.store.ListServices(ctx, f)
			if err != nil {
				return false, err
			}
			return len(items) > maxRows, nil
		},
		formatRow,
	)
}

type csvStreamWriter struct {
	w          http.ResponseWriter
	flusher    http.Flusher
	canFlush   bool
	cw         *csv.Writer
	headerSent bool
	written    int
}

func newCSVStreamWriter(w http.ResponseWriter) *csvStreamWriter {
	flusher, canFlush := w.(http.Flusher)
	return &csvStreamWriter{w: w, flusher: flusher, canFlush: canFlush}
}

func (sw *csvStreamWriter) start(filename string, headers []string, truncated bool) error {
	h := sw.w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	h.Set("X-Export-Truncated", strconv.FormatBool(truncated))
	h.Set("Cache-Control", "no-store")
	sw.w.WriteHeader(http.StatusOK)
	sw.headerSent = true

	if _, err := sw.w.Write([]byte(csvUTF8BOM)); err != nil {
		return errCSVWriteStopped
	}
	sw.cw = csv.NewWriter(sw.w)
	sw.cw.UseCRLF = true
	if err := sw.cw.Write(headers); err != nil {
		return errCSVWriteStopped
	}
	sw.cw.Flush()
	if sw.cw.Error() != nil {
		return errCSVWriteStopped
	}
	return nil
}

func writeCSVBatch[T any](ctx context.Context, sw *csvStreamWriter, batch []T, maxRows int, formatRow func(T) []string) error {
	for i := range batch {
		if sw.written >= maxRows {
			break
		}
		if ctx.Err() != nil {
			return errCSVWriteStopped
		}
		if err := sw.cw.Write(formatRow(batch[i])); err != nil {
			return errCSVWriteStopped
		}
		sw.written++
	}
	sw.cw.Flush()
	if sw.cw.Error() != nil {
		return errCSVWriteStopped
	}
	if sw.canFlush {
		sw.flusher.Flush()
	}
	return nil
}

func streamCSVExportFromSnapshot[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	filename string,
	headers []string,
	streamFn func(ctx context.Context, batchSize, maxRows int, onHeader func(bool) error, onBatch func([]T) error) error,
	formatRow func(T) []string,
) {
	ctx := r.Context()
	batchSize, maxRows := s.csvExportLimits()
	sw := newCSVStreamWriter(w)

	err := streamFn(
		ctx,
		batchSize,
		maxRows,
		func(truncated bool) error {
			return sw.start(filename, headers, truncated)
		},
		func(batch []T) error {
			return writeCSVBatch(ctx, sw, batch, maxRows, formatRow)
		},
	)
	if err == nil || errors.Is(err, errCSVWriteStopped) || ctx.Err() != nil {
		return
	}
	if !sw.headerSent {
		s.writeInternalError(w, r, "csv export query failed", err)
		return
	}
	s.logger.Warn("csv export stream failed",
		"request_id", RequestIDFromContext(ctx),
		"filename", filename,
		"written", sw.written,
		"err", err,
	)
	panic(http.ErrAbortHandler)
}

func streamCSVExport[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	filename string,
	headers []string,
	fetch func(ctx context.Context, cursor string, limit int) ([]T, string, error),
	probeTruncated func(ctx context.Context, maxRows int) (bool, error),
	formatRow func(T) []string,
) {
	ctx := r.Context()
	batchSize, maxRows := s.csvExportLimits()
	firstLimit := nextCSVBatchLimit(0, batchSize, maxRows)

	items, nextCursor, err := fetch(ctx, "", firstLimit)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.writeInternalError(w, r, "csv export query failed", err)
		return
	}

	var truncated bool
	switch classifyFirstCSVBatch(len(items), nextCursor, maxRows) {
	case csvNotTruncated:
		truncated = false
	case csvTruncated:
		truncated = true
	case csvNeedTruncationProbe:
		truncated, err = probeTruncated(ctx, maxRows)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.writeInternalError(w, r, "csv export truncation probe failed", err)
			return
		}
	}

	sw := newCSVStreamWriter(w)
	if err := sw.start(filename, headers, truncated); err != nil {
		return
	}
	if len(items) > 0 {
		if err := writeCSVBatch(ctx, sw, items, maxRows, formatRow); err != nil {
			return
		}
	}

	for nextCursor != "" && sw.written < maxRows {
		if ctx.Err() != nil {
			return
		}
		limit := nextCSVBatchLimit(sw.written, batchSize, maxRows)
		if limit <= 0 {
			break
		}
		items, nextCursor, err = fetch(ctx, nextCursor, limit)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Warn("csv export stream chunk failed",
				"request_id", RequestIDFromContext(ctx),
				"filename", filename,
				"written", sw.written,
				"err", err,
			)
			panic(http.ErrAbortHandler)
		}
		if len(items) == 0 {
			break
		}
		if err := writeCSVBatch(ctx, sw, items, maxRows, formatRow); err != nil {
			return
		}
	}
}
