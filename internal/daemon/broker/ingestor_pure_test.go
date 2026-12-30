// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

func TestDiffSchedulerWorkers(t *testing.T) {
	ep := func(name, addr string, port int, scheme, realm string, active bool) rpc.PeerEndpoint {
		return rpc.PeerEndpoint{
			Name:    name,
			Role:    domain.RoleScheduler,
			Address: addr,
			Port:    port,
			Scheme:  scheme,
			Realm:   realm,
			Active:  active,
		}
	}

	tests := []struct {
		name       string
		active     map[string]rpc.PeerEndpoint
		standby    bool
		schedulers []rpc.PeerEndpoint
		want       schedulerWorkerDiff
	}{
		{
			name: "empty active and empty configured",
		},
		{
			name: "start new active schedulers sorted and ignore inactive or unnamed entries",
			schedulers: []rpc.PeerEndpoint{
				ep("sched-b", "10.0.0.2", 7768, "http", "All", true),
				ep("sched-inactive", "10.0.0.3", 7768, "http", "All", false),
				ep("", "10.0.0.4", 7768, "http", "All", true),
				ep("sched-a", "10.0.0.1", 7768, "http", "All", true),
			},
			want: schedulerWorkerDiff{
				Start: []rpc.PeerEndpoint{
					ep("sched-a", "10.0.0.1", 7768, "http", "All", true),
					ep("sched-b", "10.0.0.2", 7768, "http", "All", true),
				},
			},
		},
		{
			name: "unchanged endpoint ignores non-endpoint metadata changes",
			active: map[string]rpc.PeerEndpoint{
				"sched-1": ep("sched-1", "10.0.0.1", 7768, "http", "All", true),
			},
			schedulers: []rpc.PeerEndpoint{
				{
					Name:           "sched-1",
					Role:           domain.RoleScheduler,
					Address:        "10.0.0.1",
					Port:           7768,
					Scheme:         "http",
					Realm:          "All",
					Active:         true,
					Spare:          true,
					LeaderEpoch:    9,
					SchedulerEpoch: 42,
					Modules:        []string{"mod-a"},
				},
			},
			want: schedulerWorkerDiff{},
		},
		{
			name: "restart on address port scheme or realm change",
			active: map[string]rpc.PeerEndpoint{
				"s-addr":   ep("s-addr", "10.0.0.1", 7768, "http", "All", true),
				"s-port":   ep("s-port", "10.0.0.2", 7768, "http", "All", true),
				"s-scheme": ep("s-scheme", "10.0.0.3", 7768, "http", "All", true),
				"s-realm":  ep("s-realm", "10.0.0.4", 7768, "http", "EU", true),
			},
			schedulers: []rpc.PeerEndpoint{
				ep("s-realm", "10.0.0.4", 7768, "http", "US", true),
				ep("s-scheme", "10.0.0.3", 7768, "https", "All", true),
				ep("s-port", "10.0.0.2", 7769, "http", "All", true),
				ep("s-addr", "10.0.1.1", 7768, "http", "All", true),
			},
			want: schedulerWorkerDiff{
				Restart: []rpc.PeerEndpoint{
					ep("s-addr", "10.0.1.1", 7768, "http", "All", true),
					ep("s-port", "10.0.0.2", 7769, "http", "All", true),
					ep("s-realm", "10.0.0.4", 7768, "http", "US", true),
					ep("s-scheme", "10.0.0.3", 7768, "https", "All", true),
				},
			},
		},
		{
			name: "standby stops all active workers and starts none",
			active: map[string]rpc.PeerEndpoint{
				"sched-b": ep("sched-b", "10.0.0.2", 7768, "http", "All", true),
				"sched-a": ep("sched-a", "10.0.0.1", 7768, "http", "All", true),
			},
			standby: true,
			schedulers: []rpc.PeerEndpoint{
				ep("sched-a", "10.0.0.1", 7768, "http", "All", true),
				ep("sched-c", "10.0.0.3", 7768, "http", "All", true),
			},
			want: schedulerWorkerDiff{
				Stop: []string{"sched-a", "sched-b"},
			},
		},
		{
			name: "combined stop restart start and keep",
			active: map[string]rpc.PeerEndpoint{
				"sched-keep":    ep("sched-keep", "10.0.0.1", 7768, "http", "All", true),
				"sched-removed": ep("sched-removed", "10.0.0.2", 7768, "http", "All", true),
				"sched-off":     ep("sched-off", "10.0.0.3", 7768, "http", "All", true),
				"sched-moved":   ep("sched-moved", "10.0.0.4", 7768, "http", "All", true),
			},
			schedulers: []rpc.PeerEndpoint{
				ep("sched-keep", "10.0.0.1", 7768, "http", "All", true),
				ep("sched-off", "10.0.0.3", 7768, "http", "All", false),
				ep("sched-moved", "10.0.0.9", 7768, "http", "All", true),
				ep("sched-new", "10.0.0.5", 7768, "http", "All", true),
			},
			want: schedulerWorkerDiff{
				Stop:    []string{"sched-off", "sched-removed"},
				Restart: []rpc.PeerEndpoint{ep("sched-moved", "10.0.0.9", 7768, "http", "All", true)},
				Start:   []rpc.PeerEndpoint{ep("sched-new", "10.0.0.5", 7768, "http", "All", true)},
			},
		},
		{
			name: "duplicate scheduler names skip inactive and let later active win",
			active: map[string]rpc.PeerEndpoint{
				"sched-1": ep("sched-1", "10.0.0.1", 7768, "http", "All", true),
			},
			schedulers: []rpc.PeerEndpoint{
				ep("sched-1", "10.0.0.1", 7768, "http", "All", true),
				ep("sched-1", "10.0.0.9", 7768, "http", "All", false), // ignored because inactive
				ep("sched-2", "10.0.0.2", 7768, "http", "All", true),
				ep("sched-2", "10.0.0.3", 7768, "http", "All", true), // later active wins
			},
			want: schedulerWorkerDiff{
				Start: []rpc.PeerEndpoint{ep("sched-2", "10.0.0.3", 7768, "http", "All", true)},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := diffSchedulerWorkers(tc.active, tc.standby, tc.schedulers)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("diffSchedulerWorkers() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestIsStaleBrokResponse(t *testing.T) {
	tests := []struct {
		name      string
		curEpoch  int64
		respEpoch int64
		want      bool
	}{
		{"both zero un-epoched", 0, 0, false},
		{"cur zero resp positive", 0, 1, false},
		{"cur zero resp negative", 0, -1, true},
		{"cur positive resp zero rejected", 5, 0, true},
		{"cur positive resp negative rejected", 5, -2, true},
		{"resp regressed below cur", 5, 4, true},
		{"equal positive epoch", 5, 5, false},
		{"advanced epoch", 5, 6, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isStaleBrokResponse(tc.curEpoch, tc.respEpoch); got != tc.want {
				t.Fatalf("isStaleBrokResponse(%d, %d) = %v, want %v", tc.curEpoch, tc.respEpoch, got, tc.want)
			}
		})
	}
}

func TestSelectBrokFetchMode(t *testing.T) {
	tests := []struct {
		name  string
		state schedIngestState
		round int
		wait  time.Duration
		want  brokFetchMode
	}{
		{"cold start at seq 0 overrides long poll", schedIngestState{lastSeq: 0, coldStart: true}, 0, 100 * time.Millisecond, brokFetchColdStart},
		{"cold start at seq 0 on later round", schedIngestState{lastSeq: 0, coldStart: true}, 2, 0, brokFetchColdStart},
		{"coldStart ignored once lastSeq > 0", schedIngestState{lastSeq: 5, coldStart: true}, 0, 100 * time.Millisecond, brokFetchLongPoll},
		{"long poll on round 0 with positive wait", schedIngestState{lastSeq: 5}, 0, 100 * time.Millisecond, brokFetchLongPoll},
		{"standard on round 0 with zero wait", schedIngestState{lastSeq: 5}, 0, 0, brokFetchStandard},
		{"standard on subsequent round even with positive wait", schedIngestState{lastSeq: 5}, 1, 100 * time.Millisecond, brokFetchStandard},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := selectBrokFetchMode(tc.state, tc.round, tc.wait); got != tc.want {
				t.Fatalf("selectBrokFetchMode() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestApplyLoadedBrokCursor(t *testing.T) {
	base := schedIngestState{heldLease: "broker:ingest:sched-1"}
	tests := []struct {
		name string
		cur  *store.BrokCursor
		want schedIngestState
	}{
		{
			name: "nil cursor triggers coldStart",
			cur:  nil,
			want: schedIngestState{heldLease: "broker:ingest:sched-1", coldStart: true, cursorLoaded: true},
		},
		{
			name: "existing cursor with positive seq",
			cur:  &store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 7, LastSeq: 42},
			want: schedIngestState{heldLease: "broker:ingest:sched-1", lastSeq: 42, schedulerEpoch: 7, coldStart: false, cursorLoaded: true},
		},
		{
			name: "existing cursor with zero seq",
			cur:  &store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 3, LastSeq: 0},
			want: schedIngestState{heldLease: "broker:ingest:sched-1", lastSeq: 0, schedulerEpoch: 3, coldStart: false, cursorLoaded: true},
		},
		{
			name: "existing cursor with negative seq clamped to zero",
			cur:  &store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 3, LastSeq: -5},
			want: schedIngestState{heldLease: "broker:ingest:sched-1", lastSeq: 0, schedulerEpoch: 3, coldStart: false, cursorLoaded: true},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := applyLoadedBrokCursor(base, tc.cur); got != tc.want {
				t.Fatalf("applyLoadedBrokCursor() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestApplyAuthoritativeCursorOnStaleEpoch(t *testing.T) {
	base := schedIngestState{
		lastSeq:        10,
		schedulerEpoch: 5,
		cursorLoaded:   true,
		heldLease:      "broker:ingest:sched-1",
		brokFailure:    brokFailureState{seq: 11, count: 2},
	}
	tests := []struct {
		name string
		cur  *store.BrokCursor
		want schedIngestState
	}{
		{
			name: "nil cursor leaves state untouched",
			cur:  nil,
			want: base,
		},
		{
			name: "higher authoritative epoch updates epoch seq and clears failure",
			cur:  &store.BrokCursor{SchedulerEpoch: 8, LastSeq: 20},
			want: schedIngestState{lastSeq: 20, schedulerEpoch: 8, cursorLoaded: true, heldLease: "broker:ingest:sched-1"},
		},
		{
			name: "higher epoch with negative LastSeq keeps old lastSeq",
			cur:  &store.BrokCursor{SchedulerEpoch: 8, LastSeq: -1},
			want: schedIngestState{lastSeq: 10, schedulerEpoch: 8, cursorLoaded: true, heldLease: "broker:ingest:sched-1"},
		},
		{
			name: "same epoch with higher seq advances seq",
			cur:  &store.BrokCursor{SchedulerEpoch: 5, LastSeq: 25},
			want: schedIngestState{lastSeq: 25, schedulerEpoch: 5, cursorLoaded: true, heldLease: "broker:ingest:sched-1", brokFailure: brokFailureState{seq: 11, count: 2}},
		},
		{
			name: "same epoch with lower seq does not regress",
			cur:  &store.BrokCursor{SchedulerEpoch: 5, LastSeq: 3},
			want: base,
		},
		{
			name: "lower epoch does not regress",
			cur:  &store.BrokCursor{SchedulerEpoch: 4, LastSeq: 99},
			want: base,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := applyAuthoritativeCursorOnStaleEpoch(base, tc.cur); got != tc.want {
				t.Fatalf("applyAuthoritativeCursorOnStaleEpoch() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideEmptyBrokBatch(t *testing.T) {
	tests := []struct {
		name  string
		state schedIngestState
		after uint64
		resp  rpc.BrokBatchResponse
		want  emptyBrokBatchDecision
	}{
		{
			name: "epoch advance without reset and LastSeq equal to after forces initial sync",
			state: schedIngestState{
				lastSeq:        5,
				schedulerEpoch: 5,
				cursorLoaded:   true,
				coldStart:      true,
				heldLease:      "broker:ingest:sched-1",
				brokFailure:    brokFailureState{seq: 6, count: 1},
			},
			after: 5,
			resp:  rpc.BrokBatchResponse{LastSeq: 5, SchedulerEpoch: 7, Reset: false},
			want: emptyBrokBatchDecision{
				action: emptyBatchForceInitialSync,
				nextState: schedIngestState{
					lastSeq:        0,
					schedulerEpoch: 7,
					cursorLoaded:   true,
					coldStart:      false,
					heldLease:      "broker:ingest:sched-1",
				},
				nextEpoch: 7,
				nextSeq:   0,
				step:      ingestMore,
			},
		},
		{
			name: "epoch advance without reset when curEpoch is zero stays up-to-date",
			state: schedIngestState{
				lastSeq:        5,
				schedulerEpoch: 0,
				cursorLoaded:   true,
			},
			after: 5,
			resp:  rpc.BrokBatchResponse{LastSeq: 10, SchedulerEpoch: 3, Reset: false},
			want: emptyBrokBatchDecision{
				action: emptyBatchUpToDate,
				nextState: schedIngestState{
					lastSeq:        5,
					schedulerEpoch: 0,
					cursorLoaded:   true,
				},
				step: ingestUpToDate,
			},
		},
		{
			name: "reset flag persists cursor with max epoch and clears coldStart and failure",
			state: schedIngestState{
				lastSeq:        100,
				schedulerEpoch: 1,
				cursorLoaded:   true,
				coldStart:      true,
				heldLease:      "broker:ingest:sched-1",
				brokFailure:    brokFailureState{seq: 101, count: 2},
			},
			after: 100,
			resp:  rpc.BrokBatchResponse{LastSeq: 0, SchedulerEpoch: 2, Reset: true},
			want: emptyBrokBatchDecision{
				action: emptyBatchPersistResetCursor,
				nextState: schedIngestState{
					lastSeq:        0,
					schedulerEpoch: 2,
					cursorLoaded:   true,
					coldStart:      false,
					heldLease:      "broker:ingest:sched-1",
				},
				nextEpoch: 2,
				nextSeq:   0,
				step:      ingestUpToDate,
			},
		},
		{
			name: "reset true with bumped epoch and LastSeq >= after takes persist-reset path",
			state: schedIngestState{
				lastSeq:        5,
				schedulerEpoch: 5,
				cursorLoaded:   true,
			},
			after: 5,
			resp:  rpc.BrokBatchResponse{LastSeq: 8, SchedulerEpoch: 6, Reset: true},
			want: emptyBrokBatchDecision{
				action: emptyBatchPersistResetCursor,
				nextState: schedIngestState{
					lastSeq:        8,
					schedulerEpoch: 6,
					cursorLoaded:   true,
				},
				nextEpoch: 6,
				nextSeq:   8,
				step:      ingestUpToDate,
			},
		},
		{
			name: "rewind LastSeq < after without reset flag persists cursor and keeps higher curEpoch",
			state: schedIngestState{
				lastSeq:        50,
				schedulerEpoch: 4,
				cursorLoaded:   true,
				coldStart:      true,
				brokFailure:    brokFailureState{seq: 51, count: 1},
			},
			after: 50,
			resp:  rpc.BrokBatchResponse{LastSeq: 12, SchedulerEpoch: 4, Reset: false},
			want: emptyBrokBatchDecision{
				action: emptyBatchPersistResetCursor,
				nextState: schedIngestState{
					lastSeq:        12,
					schedulerEpoch: 4,
					cursorLoaded:   true,
					coldStart:      false,
				},
				nextEpoch: 4,
				nextSeq:   12,
				step:      ingestUpToDate,
			},
		},
		{
			name: "rewind when both epochs are zero leaves epoch zero",
			state: schedIngestState{
				lastSeq:      10,
				cursorLoaded: true,
			},
			after: 10,
			resp:  rpc.BrokBatchResponse{LastSeq: 0, SchedulerEpoch: 0, Reset: false},
			want: emptyBrokBatchDecision{
				action: emptyBatchPersistResetCursor,
				nextState: schedIngestState{
					lastSeq:      0,
					cursorLoaded: true,
				},
				nextEpoch: 0,
				nextSeq:   0,
				step:      ingestUpToDate,
			},
		},
		{
			name: "steady empty batch same epoch is up to date",
			state: schedIngestState{
				lastSeq:        10,
				schedulerEpoch: 4,
				cursorLoaded:   true,
				heldLease:      "broker:ingest:sched-1",
			},
			after: 10,
			resp:  rpc.BrokBatchResponse{LastSeq: 10, SchedulerEpoch: 4, Reset: false},
			want: emptyBrokBatchDecision{
				action: emptyBatchUpToDate,
				nextState: schedIngestState{
					lastSeq:        10,
					schedulerEpoch: 4,
					cursorLoaded:   true,
					heldLease:      "broker:ingest:sched-1",
				},
				step: ingestUpToDate,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := decideEmptyBrokBatch(tc.state, tc.after, tc.resp)
			if got != tc.want {
				t.Fatalf("decideEmptyBrokBatch() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideFastBatchError(t *testing.T) {
	var dummy map[string]any
	syntaxErr := json.Unmarshal([]byte(`{bad`), &dummy)
	typeErr := json.Unmarshal([]byte(`{"name": 123}`), &domain.HostStatus{})

	tests := []struct {
		name   string
		err    error
		ctxErr error
		want   fastBatchErrorAction
	}{
		{"lease lost direct", store.ErrLeaseNotHeld, nil, fastBatchLeaseLost},
		{"lease lost wrapped overrides canceled ctx", fmt.Errorf("tx: %w", store.ErrLeaseNotHeld), context.Canceled, fastBatchLeaseLost},
		{"stale epoch direct", store.ErrStaleEpoch, nil, fastBatchStaleEpoch},
		{"stale epoch wrapped overrides canceled ctx", fmt.Errorf("tx: %w", store.ErrStaleEpoch), context.DeadlineExceeded, fastBatchStaleEpoch},
		{"long output desync", fmt.Errorf("codec: %w", store.ErrLongOutputDesync), context.Canceled, fastBatchLongOutputDesync},
		{"caller ctx canceled overrides permanent err", domain.ErrValidation, context.Canceled, fastBatchContextCanceled},
		{"caller ctx deadline exceeded", domain.ErrValidation, context.DeadlineExceeded, fastBatchContextCanceled},
		{"returned context.Canceled error", fmt.Errorf("query: %w", context.Canceled), nil, fastBatchContextCanceled},
		{"returned context.DeadlineExceeded error", context.DeadlineExceeded, nil, fastBatchContextCanceled},
		{"store.ErrTransient wrapped", fmt.Errorf("pg: %w", store.ErrTransient), nil, fastBatchTransientRetry},
		{"generic unknown db error treated as transient", errors.New("connection pool exhausted"), nil, fastBatchTransientRetry},
		{"pg deadlock 40P01 transient", fakeSQLStateErr{code: "40P01", msg: "deadlock"}, nil, fastBatchTransientRetry},
		{"pg serialization 40001 transient", fakeSQLStateErr{code: "40001", msg: "serialization"}, nil, fastBatchTransientRetry},
		{"pg admin shutdown 57P01 transient", fakeSQLStateErr{code: "57P01", msg: "shutdown"}, nil, fastBatchTransientRetry},
		{"pg lock not available 55P03 transient", fakeSQLStateErr{code: "55P03", msg: "lock"}, nil, fastBatchTransientRetry},
		{"domain validation permanent", fmt.Errorf("host: %w", domain.ErrValidation), nil, fastBatchPoisonFallback},
		{"store validation permanent", fmt.Errorf("row: %w", store.ErrValidation), nil, fastBatchPoisonFallback},
		{"json syntax error permanent", syntaxErr, nil, fastBatchPoisonFallback},
		{"json unmarshal type error permanent", typeErr, nil, fastBatchPoisonFallback},
		{"json unsupported type permanent", &json.UnsupportedTypeError{}, nil, fastBatchPoisonFallback},
		{"json unsupported value permanent", &json.UnsupportedValueError{}, nil, fastBatchPoisonFallback},
		{"pg data exception 22P02 permanent", fakeSQLStateErr{code: "22P02", msg: "invalid input syntax"}, nil, fastBatchPoisonFallback},
		{"pg integrity violation 23505 permanent", fakeSQLStateErr{code: "23505", msg: "duplicate key"}, nil, fastBatchPoisonFallback},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideFastBatchError(tc.err, tc.ctxErr); got != tc.want {
				t.Fatalf("decideFastBatchError(%v, %v) = %v, want %v", tc.err, tc.ctxErr, got, tc.want)
			}
		})
	}
}

func TestDecideIndividualBrokFailure(t *testing.T) {
	base := schedIngestState{
		lastSeq:        10,
		schedulerEpoch: 3,
		cursorLoaded:   true,
		coldStart:      true,
		heldLease:      "broker:ingest:sched-1",
	}
	permErr := fmt.Errorf("bad payload: %w", domain.ErrValidation)

	tests := []struct {
		name       string
		state      schedIngestState
		seq        uint64
		err        error
		ctxErr     error
		maxRetries int
		want       individualBrokFailureDecision
	}{
		{
			name:       "lease lost clears entire state",
			state:      base,
			seq:        11,
			err:        store.ErrLeaseNotHeld,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action:    individualFailLeaseLost,
				nextState: schedIngestState{},
			},
		},
		{
			name:       "stale epoch preserves state for authoritative refresh",
			state:      base,
			seq:        11,
			err:        store.ErrStaleEpoch,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action:    individualFailStaleEpoch,
				nextState: base,
			},
		},
		{
			name:       "long_output desync resets lastSeq to zero and disables coldStart",
			state:      base,
			seq:        11,
			err:        store.ErrLongOutputDesync,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailLongOutputDesync,
				nextState: schedIngestState{
					lastSeq:        0,
					schedulerEpoch: 3,
					cursorLoaded:   true,
					coldStart:      false,
					heldLease:      "broker:ingest:sched-1",
				},
			},
		},
		{
			name: "context error halts without touching retry count",
			state: schedIngestState{
				lastSeq:     10,
				brokFailure: brokFailureState{seq: 11, count: 2},
			},
			seq:        11,
			err:        permErr,
			ctxErr:     context.Canceled,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailContextCanceled,
				nextState: schedIngestState{
					lastSeq:     10,
					brokFailure: brokFailureState{seq: 11, count: 2},
				},
			},
		},
		{
			name: "transient DB error halts without incrementing retry count",
			state: schedIngestState{
				lastSeq:     10,
				brokFailure: brokFailureState{seq: 11, count: 2},
			},
			seq:        11,
			err:        fakeSQLStateErr{code: "40P01", msg: "deadlock"},
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailTransientHalt,
				nextState: schedIngestState{
					lastSeq:     10,
					brokFailure: brokFailureState{seq: 11, count: 2},
				},
			},
		},
		{
			name:       "permanent failure attempt 1 records seq and halts",
			state:      base,
			seq:        11,
			err:        permErr,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailRetryHalt,
				nextState: schedIngestState{
					lastSeq:        10,
					schedulerEpoch: 3,
					cursorLoaded:   true,
					coldStart:      true,
					heldLease:      "broker:ingest:sched-1",
					brokFailure:    brokFailureState{seq: 11, count: 1},
				},
				attempts: 1,
			},
		},
		{
			name: "permanent failure attempt 2 increments count and halts",
			state: schedIngestState{
				lastSeq:     10,
				brokFailure: brokFailureState{seq: 11, count: 1},
			},
			seq:        11,
			err:        permErr,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailRetryHalt,
				nextState: schedIngestState{
					lastSeq:     10,
					brokFailure: brokFailureState{seq: 11, count: 2},
				},
				attempts: 2,
			},
		},
		{
			name: "permanent failure attempt 3 dead-letters and clears failure state",
			state: schedIngestState{
				lastSeq:     10,
				brokFailure: brokFailureState{seq: 11, count: 2},
			},
			seq:        11,
			err:        permErr,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailDeadLetterAdvance,
				nextState: schedIngestState{
					lastSeq:     10,
					brokFailure: brokFailureState{},
				},
				attempts: 3,
			},
		},
		{
			name: "permanent failure on different seq resets counter to 1",
			state: schedIngestState{
				lastSeq:     10,
				brokFailure: brokFailureState{seq: 11, count: 2},
			},
			seq:        12,
			err:        permErr,
			maxRetries: 3,
			want: individualBrokFailureDecision{
				action: individualFailRetryHalt,
				nextState: schedIngestState{
					lastSeq:     10,
					brokFailure: brokFailureState{seq: 12, count: 1},
				},
				attempts: 1,
			},
		},
		{
			name:       "maxRetries=1 dead-letters immediately",
			state:      base,
			seq:        11,
			err:        permErr,
			maxRetries: 1,
			want: individualBrokFailureDecision{
				action:    individualFailDeadLetterAdvance,
				nextState: base,
				attempts:  1,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := decideIndividualBrokFailure(tc.state, tc.seq, tc.err, tc.ctxErr, tc.maxRetries)
			if got != tc.want {
				t.Fatalf("decideIndividualBrokFailure() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideIndividualBatchAdvance(t *testing.T) {
	broksN := func(n int) []domain.Brok {
		return make([]domain.Brok, n)
	}

	tests := []struct {
		name          string
		after         uint64
		curEpoch      int64
		resp          rpc.BrokBatchResponse
		contiguousSeq uint64
		failed        bool
		fetchLimit    int
		wantSeq       uint64
		wantEpoch     int64
		wantAdvance   bool
		wantStep      ingestStep
	}{
		{
			name:          "normal partial progress before failure advances and retries",
			after:         10,
			curEpoch:      2,
			resp:          rpc.BrokBatchResponse{Broks: broksN(3), LastSeq: 13, SchedulerEpoch: 2},
			contiguousSeq: 11,
			failed:        true,
			fetchLimit:    2000,
			wantSeq:       11,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestRetry,
		},
		{
			name:          "normal failure on first brok does not advance",
			after:         10,
			curEpoch:      2,
			resp:          rpc.BrokBatchResponse{Broks: broksN(3), LastSeq: 13, SchedulerEpoch: 2},
			contiguousSeq: 10,
			failed:        true,
			fetchLimit:    2000,
			wantSeq:       10,
			wantEpoch:     0,
			wantAdvance:   false,
			wantStep:      ingestRetry,
		},
		{
			name:          "normal complete partial page advances and reports up-to-date",
			after:         10,
			curEpoch:      2,
			resp:          rpc.BrokBatchResponse{Broks: broksN(3), LastSeq: 13, SchedulerEpoch: 2},
			contiguousSeq: 13,
			failed:        false,
			fetchLimit:    2000,
			wantSeq:       13,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestUpToDate,
		},
		{
			name:          "normal complete full page advances and requests more",
			after:         10,
			curEpoch:      2,
			resp:          rpc.BrokBatchResponse{Broks: broksN(5), LastSeq: 15, SchedulerEpoch: 2},
			contiguousSeq: 15,
			failed:        false,
			fetchLimit:    5,
			wantSeq:       15,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestMore,
		},
		{
			name:          "reset batch with failure on first brok persists reset to seq 0",
			after:         100,
			curEpoch:      1,
			resp:          rpc.BrokBatchResponse{Broks: broksN(2), LastSeq: 2, SchedulerEpoch: 2, Reset: true},
			contiguousSeq: 0,
			failed:        true,
			fetchLimit:    2000,
			wantSeq:       0,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestRetry,
		},
		{
			name:          "reset batch with zero contiguous seq and no failure adopts resp.LastSeq",
			after:         100,
			curEpoch:      1,
			resp:          rpc.BrokBatchResponse{Broks: broksN(1), LastSeq: 42, SchedulerEpoch: 2, Reset: true},
			contiguousSeq: 0,
			failed:        false,
			fetchLimit:    2000,
			wantSeq:       42,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestUpToDate,
		},
		{
			name:          "reset batch with contiguous progress uses contiguousSeq",
			after:         100,
			curEpoch:      1,
			resp:          rpc.BrokBatchResponse{Broks: broksN(2), LastSeq: 42, SchedulerEpoch: 2, Reset: true},
			contiguousSeq: 10,
			failed:        false,
			fetchLimit:    2000,
			wantSeq:       10,
			wantEpoch:     2,
			wantAdvance:   true,
			wantStep:      ingestUpToDate,
		},
		{
			name:          "epoch bump without reset flag treated as epoch reset",
			after:         50,
			curEpoch:      3,
			resp:          rpc.BrokBatchResponse{Broks: broksN(2), LastSeq: 2, SchedulerEpoch: 5, Reset: false},
			contiguousSeq: 0,
			failed:        true,
			fetchLimit:    2000,
			wantSeq:       0,
			wantEpoch:     5,
			wantAdvance:   true,
			wantStep:      ingestRetry,
		},
		{
			name:          "curEpoch zero with positive respEpoch is not treated as epoch reset",
			after:         50,
			curEpoch:      0,
			resp:          rpc.BrokBatchResponse{Broks: broksN(2), LastSeq: 52, SchedulerEpoch: 5, Reset: false},
			contiguousSeq: 50,
			failed:        true,
			fetchLimit:    2000,
			wantSeq:       50,
			wantEpoch:     0,
			wantAdvance:   false,
			wantStep:      ingestRetry,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotSeq, gotEpoch, gotAdv, gotStep := decideIndividualBatchAdvance(tc.after, tc.curEpoch, tc.resp, tc.contiguousSeq, tc.failed, tc.fetchLimit)
			if gotSeq != tc.wantSeq || gotEpoch != tc.wantEpoch || gotAdv != tc.wantAdvance || gotStep != tc.wantStep {
				t.Fatalf("decideIndividualBatchAdvance() = (%d, %d, %v, %v), want (%d, %d, %v, %v)",
					gotSeq, gotEpoch, gotAdv, gotStep, tc.wantSeq, tc.wantEpoch, tc.wantAdvance, tc.wantStep)
			}
		})
	}
}

func TestInitialContiguousSeq(t *testing.T) {
	if got := initialContiguousSeq(50, 2, rpc.BrokBatchResponse{SchedulerEpoch: 2}); got != 50 {
		t.Fatalf("same epoch no reset: got %d, want 50", got)
	}
	if got := initialContiguousSeq(50, 2, rpc.BrokBatchResponse{SchedulerEpoch: 2, Reset: true}); got != 0 {
		t.Fatalf("explicit reset: got %d, want 0", got)
	}
	if got := initialContiguousSeq(50, 2, rpc.BrokBatchResponse{SchedulerEpoch: 3}); got != 0 {
		t.Fatalf("epoch advance: got %d, want 0", got)
	}
	if got := initialContiguousSeq(50, 0, rpc.BrokBatchResponse{SchedulerEpoch: 3}); got != 50 {
		t.Fatalf("curEpoch=0: got %d, want 50", got)
	}
}

func TestApplyStateHelpersAndBrokToStreamEvent(t *testing.T) {
	start := schedIngestState{
		lastSeq:        10,
		schedulerEpoch: 5,
		cursorLoaded:   true,
		coldStart:      true,
		heldLease:      "broker:ingest:sched-1",
		brokFailure:    brokFailureState{seq: 11, count: 2},
	}

	// applyFastBatchSuccess clears coldStart + brokFailure and never regresses epoch.
	fast := applyFastBatchSuccess(start, 25, 4)
	wantFast := schedIngestState{
		lastSeq:        25,
		schedulerEpoch: 5,
		cursorLoaded:   true,
		coldStart:      false,
		heldLease:      "broker:ingest:sched-1",
	}
	if fast != wantFast {
		t.Fatalf("applyFastBatchSuccess (lower epoch) = %+v, want %+v", fast, wantFast)
	}
	fastBump := applyFastBatchSuccess(start, 25, 8)
	if fastBump.schedulerEpoch != 8 {
		t.Fatalf("applyFastBatchSuccess (higher epoch) epoch = %d, want 8", fastBump.schedulerEpoch)
	}

	// applyIndividualCursorAdvance preserves brokFailure so a failed subsequent brok keeps its retry count.
	indiv := applyIndividualCursorAdvance(start, 11, 6)
	wantIndiv := schedIngestState{
		lastSeq:        11,
		schedulerEpoch: 6,
		cursorLoaded:   true,
		coldStart:      false,
		heldLease:      "broker:ingest:sched-1",
		brokFailure:    brokFailureState{seq: 11, count: 2},
	}
	if indiv != wantIndiv {
		t.Fatalf("applyIndividualCursorAdvance = %+v, want %+v", indiv, wantIndiv)
	}

	// brokToStreamEvent propagates SHA256 and sets LongOutputChanged only for zstd sidecars.
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	evZstd := brokToStreamEvent(domain.Brok{
		Type:             domain.BrokHostStatus,
		Source:           "sched-1",
		Timestamp:        ts,
		Payload:          json.RawMessage(`{"name":"h1"}`),
		LongOutputMode:   domain.BrokLongOutputZstd,
		LongOutputSHA256: "abc123",
	})
	if evZstd.Type != string(domain.BrokHostStatus) || evZstd.LongOutputSHA256 != "abc123" || !evZstd.LongOutputChanged {
		t.Fatalf("unexpected zstd StreamEvent: %+v", evZstd)
	}
	evUnchanged := brokToStreamEvent(domain.Brok{
		Type:             domain.BrokHostStatus,
		Source:           "sched-1",
		Timestamp:        ts,
		LongOutputMode:   domain.BrokLongOutputUnchanged,
		LongOutputSHA256: "abc123",
	})
	if evUnchanged.LongOutputChanged || evUnchanged.LongOutputSHA256 != "abc123" {
		t.Fatalf("unexpected unchanged StreamEvent: %+v", evUnchanged)
	}
}
