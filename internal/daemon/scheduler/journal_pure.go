// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

// Pure functional core for alert journal folding, compaction, register-op queue compaction,
// and journal-to-registerOp translation. Contains zero I/O, zero locks, zero clocks,
// zero randomness, and zero logging.

// foldJournalLines parses and folds newline-delimited JSON journal records into the latest
// known state per alert ID, preserving first-dispatch order. Trailing bytes without a
// newline terminator indicate a torn write (torn=true) and are ignored without incrementing
// corruptLines. Complete lines that fail JSON unmarshaling are skipped and counted in
// corruptLines.
func foldJournalLines(data []byte) (records []journalRecord, torn bool, corruptLines int) {
	var (
		order []string
		byID  = make(map[string]*journalRecord)
		rem   = data
	)
	for len(rem) > 0 {
		nl := bytes.IndexByte(rem, '\n')
		if nl < 0 {
			torn = true
			break
		}
		line := bytes.TrimSpace(rem[:nl])
		rem = rem[nl+1:]
		if len(line) == 0 {
			continue
		}
		var rec journalRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			corruptLines++
			continue
		}
		switch {
		case rec.Dispatch != nil:
			if prev := byID[rec.Dispatch.ID]; prev == nil {
				order = append(order, rec.Dispatch.ID)
			} else if prev.Dispatch != nil {
				if rec.Dispatch.HostStatus == nil {
					rec.Dispatch.HostStatus = prev.Dispatch.HostStatus
				}
				if rec.Dispatch.ServiceStatus == nil {
					rec.Dispatch.ServiceStatus = prev.Dispatch.ServiceStatus
				}
			}
			byID[rec.Dispatch.ID] = &journalRecord{
				Dispatch: rec.Dispatch,
				Status:   domain.OutboxDispatched,
				Attempt:  rec.Dispatch.Attempts,
			}
		case byID[rec.ID] != nil:
			// The outcome of an attempt may be written after the next attempt began.
			if cur := byID[rec.ID]; rec.Attempt == 0 || rec.Attempt >= cur.Attempt {
				cur.Status, cur.Error = rec.Status, rec.Error
			}
		}
	}
	if len(order) > 0 {
		records = make([]journalRecord, 0, len(order))
		for _, id := range order {
			records = append(records, *byID[id])
		}
	}
	return records, torn, corruptLines
}

func encodeJournalRecords(records []journalRecord) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for i := range records {
		if err := enc.Encode(&records[i]); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func encodeFoldedJournalRecord(rec journalRecord) ([]byte, error) {
	if rec.Dispatch == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(journalRecord{Dispatch: rec.Dispatch}); err != nil {
		return nil, err
	}
	if rec.Status != "" && rec.Status != domain.OutboxDispatched {
		if err := enc.Encode(journalRecord{
			ID:      rec.Dispatch.ID,
			Status:  rec.Status,
			Attempt: rec.Attempt,
			Error:   rec.Error,
		}); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

// compactFoldedJournal encodes folded journal records into a minimal newline-delimited
// stream bounded by maxBytes (when maxBytes > 0). If the encoded stream exceeds maxBytes,
// oldest terminal records (Delivered/DeadLetter) are dropped first while retaining
// non-terminal dispatches; if non-terminal records alone exceed maxBytes, the newest tail
// is retained (keeping at least the single newest non-terminal record).
func compactFoldedJournal(folded []journalRecord, maxBytes int64) ([]byte, error) {
	encoded := make([][]byte, len(folded))
	var totalBytes int64
	for i, rec := range folded {
		b, err := encodeFoldedJournalRecord(rec)
		if err != nil {
			return nil, err
		}
		encoded[i] = b
		totalBytes += int64(len(b))
	}

	if maxBytes <= 0 || totalBytes <= maxBytes {
		var buf bytes.Buffer
		buf.Grow(int(totalBytes))
		for _, b := range encoded {
			buf.Write(b)
		}
		return buf.Bytes(), nil
	}

	// Drop oldest terminal records first while retaining active/unconfirmed dispatches.
	nonTerminal := make([][]byte, 0, len(folded))
	terminal := make([][]byte, 0, len(folded))
	var nonTermBytes int64
	for i, rec := range folded {
		b := encoded[i]
		if len(b) == 0 {
			continue
		}
		if rec.Status == domain.OutboxDelivered || rec.Status == domain.OutboxDeadLetter {
			terminal = append(terminal, b)
		} else {
			nonTerminal = append(nonTerminal, b)
			nonTermBytes += int64(len(b))
		}
	}

	var (
		selectedTerm [][]byte
		selectedNon  = nonTerminal
		finalBytes   = nonTermBytes
	)
	if nonTermBytes <= maxBytes {
		termStart := len(terminal)
		for i, t := range slices.Backward(terminal) {
			sz := int64(len(t))
			if finalBytes+sz > maxBytes {
				break
			}
			finalBytes += sz
			termStart = i
		}
		selectedTerm = terminal[termStart:]
	} else {
		// Hard size bound: if even nonTerminal exceeds maxBytes, retain the newest tail.
		start := 0
		for len(selectedNon)-start > 1 && finalBytes > maxBytes {
			finalBytes -= int64(len(selectedNon[start]))
			start++
		}
		selectedNon = selectedNon[start:]
	}

	var buf bytes.Buffer
	buf.Grow(int(finalBytes))
	for _, b := range selectedTerm {
		buf.Write(b)
	}
	for _, b := range selectedNon {
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// compactRegisterOps compacts ops in place to at most limit entries using four passes:
//  1. Coalescing redundant ops per alert ID (opEnqueue superseded by opDispatched/opReplaced,
//     repeated opRetry collapsed to the latest attempt).
//  2. Dropping oldest opEnqueue ops (claiming records them anyway).
//  3. Dropping oldest terminal ops that were actually persisted to the local disk journal
//     (never dropping pre-outage unjournaled terminal ops).
//  4. Trimming oldest ops as a last-resort hard memory ceiling.
//
// Dropped backing-array tail slots are cleared after every shrinking pass so dropped pointers
// become immediately eligible for garbage collection.
func compactRegisterOps(ops []registerOp, limit int, journalSafe bool) (compacted []registerOp, dropped int64, hitHardCap bool) {
	compacted, dropped, _, hitHardCap = compactRegisterOpsTracked(ops, limit, journalSafe)
	return compacted, dropped, hitHardCap
}

func compactRegisterOpsTracked(ops []registerOp, limit int, journalSafe bool) (compacted []registerOp, dropped int64, droppedJournaled bool, hitHardCap bool) {
	if limit < 0 {
		limit = 0
	}
	if len(ops) <= limit {
		return ops, 0, false, false
	}

	// Pass 1: coalesce redundant per-ID ops.
	hasLaterDispatchOrReplace := make(map[string]bool)
	lastRetryIdx := make(map[string]int)
	for i := range ops {
		op := &ops[i]
		switch op.kind {
		case opDispatched, opReplaced:
			hasLaterDispatchOrReplace[op.id] = true
		case opRetry:
			lastRetryIdx[op.id] = i
		default:
		}
	}
	out := ops[:0]
	for i := range ops {
		op := &ops[i]
		if op.kind == opEnqueue && hasLaterDispatchOrReplace[op.id] {
			continue
		}
		if op.kind == opRetry && lastRetryIdx[op.id] != i {
			continue
		}
		out = append(out, ops[i])
	}
	clear(ops[len(out):])
	ops = out
	if len(ops) <= limit {
		return ops, dropped, false, false
	}

	// Pass 2: drop opEnqueue entries first.
	excess := len(ops) - limit
	out = ops[:0]
	for i := range ops {
		if excess > 0 && ops[i].kind == opEnqueue {
			excess--
			dropped++
			continue
		}
		out = append(out, ops[i])
	}
	clear(ops[len(out):])
	ops = out
	if len(ops) <= limit {
		return ops, dropped, false, false
	}

	// Pass 3: drop oldest terminal ops ONLY if they were actually persisted to the disk journal.
	if journalSafe {
		excess = len(ops) - limit
		out = ops[:0]
		for i := range ops {
			if excess > 0 && ops[i].onJournal && ops[i].kind.isTerminal(ops[i].deadLetter) {
				excess--
				dropped++
				droppedJournaled = true
				continue
			}
			out = append(out, ops[i])
		}
		clear(ops[len(out):])
		ops = out
		if len(ops) <= limit {
			return ops, dropped, droppedJournaled, false
		}
	}

	// Pass 4: hard ceiling so in-memory ops never grow unbounded during extreme outages.
	drop := len(ops) - limit
	if drop > 0 {
		for i := range drop {
			if ops[i].onJournal {
				droppedJournaled = true
				break
			}
		}
		copy(ops, ops[drop:])
		clear(ops[len(ops)-drop:])
		ops = ops[:limit]
		dropped += int64(drop)
		return ops, dropped, droppedJournaled, true
	}
	return ops, dropped, droppedJournaled, false
}

// journalRecordToRegisterOps translates one folded journal record into the ordered register
// operations needed to reconcile it into the shared alert outbox. When closeInFlightAsUnconfirmed
// is true (recovering a prior crashed process's journal), in-flight records with no outcome are
// closed as unconfirmed with store.OutboxOwnerLostReason and returned in unconfirmed. When false
// (overflow replay in a live process), still in-flight dispatches emit only opDispatched so they
// are not prematurely closed.
func journalRecordToRegisterOps(rec journalRecord, bypassHostTerm, closeInFlightAsUnconfirmed bool) (ops []registerOp, unconfirmed *domain.OutboxEntry) {
	if rec.Dispatch == nil {
		return nil, nil
	}
	id := rec.Dispatch.ID
	ops = make([]registerOp, 1, 2)
	ops[0] = registerOp{
		kind:           opDispatched,
		id:             id,
		entry:          rec.Dispatch,
		onJournal:      true,
		bypassHostTerm: bypassHostTerm,
	}
	switch rec.Status {
	case domain.OutboxDelivered:
		ops = append(ops, registerOp{
			kind:      opDelivered,
			id:        id,
			attempt:   rec.Attempt,
			reason:    rec.Error,
			onJournal: true,
		})
	case domain.OutboxPending, domain.OutboxDeadLetter:
		ops = append(ops, registerOp{
			kind:       opRetry,
			id:         id,
			attempt:    rec.Attempt,
			reason:     rec.Error,
			deadLetter: rec.Status == domain.OutboxDeadLetter,
			onJournal:  true,
		})
	case domain.OutboxUnconfirmed:
		ops = append(ops, registerOp{
			kind:      opUnconfirmed,
			id:        id,
			attempt:   rec.Attempt,
			reason:    rec.Error,
			onJournal: true,
		})
	default:
		if closeInFlightAsUnconfirmed {
			ops = append(ops, registerOp{
				kind:      opUnconfirmed,
				id:        id,
				attempt:   rec.Attempt,
				reason:    store.OutboxOwnerLostReason,
				onJournal: true,
			})
			cp := *rec.Dispatch
			unconfirmed = &cp
		}
	}
	return ops, unconfirmed
}
