// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
	"github.com/cepalle/shinken-go/internal/store"
)

func buildRepeatingCheckOutput(host string, idx int, targetLines int) string {
	var b strings.Builder
	ts := fmt.Sprintf("2026-12-29T14:%02d:%02dZ", idx%60, (idx*7)%60)
	ip := fmt.Sprintf("10.20.%d.%d", (idx/200)+1, (idx%200)+1)
	fmt.Fprintf(&b, "HEADER host=%s ip=%s ts=%s pid=%d status=WARNING\n", host, ip, ts, 1000+idx*13)
	for line := range targetLines {
		fmt.Fprintf(&b,
			"[%s] subsystem=storage.replication host=%s node_ip=%s worker_pid=%d metric_iops=%d latency_ms=%d.%02d queue_depth=%d state=synced detail=replicating_journal_segment_batch_from_primary_to_standby_ok\n",
			ts, host, ip, 2000+idx*17+line, 4000+idx*11+line, 12+(idx+line)%50, (idx*7+line)%100, 1+(idx+line)%16,
		)
	}
	return b.String()
}

// TestOutputMutualizationContract verifies OutputDictionaryStore semantics, lossless compaction/dict
// round-trips across reads and retention snapshots, OmitLongOutput filtering, Brok sidecar decoding
// and same-batch coalescing, clearing LongOutput, and SyncSchedulerState pruning.
func TestOutputMutualizationContract(t *testing.T, newStore func() (store.Store, func())) {
	t.Helper()

	open := func(t *testing.T) store.Store {
		t.Helper()
		st, cleanup := newStore()
		if cleanup != nil {
			t.Cleanup(cleanup)
		}
		return st
	}

	t.Run("OutputDictionaryStoreCRUDAndConflict", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)

		dictStore, ok := st.(store.OutputDictionaryStore)
		if !ok {
			t.Fatalf("store %T does not implement store.OutputDictionaryStore", st)
		}

		if _, err := dictStore.GetOutputDictionary(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetOutputDictionary missing expected ErrNotFound, got %v", err)
		}

		t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		t2 := t1.Add(5 * time.Minute)
		bytesNew := []byte("raw-baseline-content-newer-dict-v2-padding-for-contract-test")
		bytesOld := []byte("raw-baseline-content-older-dict-v1-padding-for-contract-test")

		// Save newer first, older second to assert CreatedAt ASC ordering in ListOutputDictionaries.
		dNew := outputcodec.Dictionary{
			ID:            41002,
			FamilyKey:     "cmd:check_contract_b",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(bytesNew)),
			Bytes:         append([]byte(nil), bytesNew...),
			SampleCount:   20,
			CreatedAt:     t2,
			LastUsedAt:    t2,
		}
		dOld := outputcodec.Dictionary{
			ID:            41001,
			FamilyKey:     "cmd:check_contract_a",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(bytesOld)),
			Bytes:         append([]byte(nil), bytesOld...),
			SampleCount:   18,
			CreatedAt:     t1,
			LastUsedAt:    t1,
		}
		if err := dictStore.SaveOutputDictionary(ctx, dNew); err != nil {
			t.Fatalf("SaveOutputDictionary dNew: %v", err)
		}
		if err := dictStore.SaveOutputDictionary(ctx, dOld); err != nil {
			t.Fatalf("SaveOutputDictionary dOld: %v", err)
		}

		// Mutate caller slice to ensure store cloned dict bytes.
		dOld.Bytes[0] = 'X'

		gotOld, err := dictStore.GetOutputDictionary(ctx, dOld.ID)
		if err != nil {
			t.Fatalf("GetOutputDictionary dOld: %v", err)
		}
		if gotOld.FamilyKey != dOld.FamilyKey || gotOld.Kind != dOld.Kind || gotOld.ContentSHA256 != dOld.ContentSHA256 || !bytes.Equal(gotOld.Bytes, bytesOld) {
			t.Fatalf("GetOutputDictionary dOld mismatch: %+v", gotOld)
		}
		// Mutate returned slice to ensure reads also clone bytes.
		gotOld.Bytes[0] = 'Y'
		gotOldAgain, err := dictStore.GetOutputDictionary(ctx, dOld.ID)
		if err != nil || !bytes.Equal(gotOldAgain.Bytes, bytesOld) {
			t.Fatalf("GetOutputDictionary byte aliasing detected: err=%v bytes=%q", err, gotOldAgain.Bytes)
		}

		// Saving same ID with identical hash refreshes LastUsedAt without error.
		dOldAgain := dOld
		dOldAgain.Bytes = append([]byte(nil), bytesOld...)
		if err := dictStore.SaveOutputDictionary(ctx, dOldAgain); err != nil {
			t.Fatalf("idempotent SaveOutputDictionary failed: %v", err)
		}

		// Saving same ID with different hash must return store.ErrConflict.
		conflictBytes := []byte("different-content-for-conflict-check")
		dConflict := outputcodec.Dictionary{
			ID:            dOld.ID,
			FamilyKey:     dOld.FamilyKey,
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(conflictBytes)),
			Bytes:         conflictBytes,
			SampleCount:   16,
		}
		if err := dictStore.SaveOutputDictionary(ctx, dConflict); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("conflicting SaveOutputDictionary expected ErrConflict, got %v", err)
		}

		// TouchOutputDictionary succeeds and does not lose dict bytes.
		if err := dictStore.TouchOutputDictionary(ctx, dOld.ID); err != nil {
			t.Fatalf("TouchOutputDictionary: %v", err)
		}

		listed, err := dictStore.ListOutputDictionaries(ctx)
		if err != nil {
			t.Fatalf("ListOutputDictionaries: %v", err)
		}
		if len(listed) != 2 || listed[0].ID != dOld.ID || listed[1].ID != dNew.ID {
			t.Fatalf("ListOutputDictionaries expected [%d, %d] ordered by CreatedAt ASC, got %+v", dOld.ID, dNew.ID, listed)
		}
	})

	t.Run("LosslessRoundTripAndOmitLongOutput", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		const count = 32
		wantHostLong := make(map[string]string, count)
		wantHostOut := make(map[string]string, count)
		wantSvcLong := make(map[domain.ServiceKey]string, count)
		wantSvcOut := make(map[domain.ServiceKey]string, count)

		for i := range count {
			hName := fmt.Sprintf("mut-host-%02d", i)
			// Vary length across ~8 KiB to ~20 KiB.
			lines := 45 + (i%5)*18
			longOut := buildRepeatingCheckOutput(hName, i, lines)
			shortOut := fmt.Sprintf("HOST SUMMARY %02d needle-host-%02d", i, i)
			if i%4 == 0 {
				shortOut = buildRepeatingCheckOutput(hName+"-summary", i, 8) + fmt.Sprintf("needle-host-%02d", i)
			}
			wantHostLong[hName] = longOut
			wantHostOut[hName] = shortOut
			if err := st.UpsertHostStatus(ctx, domain.HostStatus{
				Name:          hName,
				Alias:         hName,
				Address:       fmt.Sprintf("10.0.1.%d", i+1),
				Realm:         "All",
				State:         domain.HostUp,
				StateType:     domain.StateHard,
				Output:        shortOut,
				LongOutput:    longOut,
				CheckCommand:  "check_host_detail",
				SchedulerName: "sched-mut",
				UpdatedAt:     now,
			}); err != nil {
				t.Fatalf("UpsertHostStatus %s: %v", hName, err)
			}

			sDesc := fmt.Sprintf("mut-svc-%02d", i)
			svcLong := buildRepeatingCheckOutput(hName+"/"+sDesc, i+100, lines)
			svcOut := fmt.Sprintf("SVC SUMMARY %02d needle-svc-%02d", i, i)
			if i%4 == 0 {
				svcOut = buildRepeatingCheckOutput(hName+"-"+sDesc+"-summary", i+100, 8) + fmt.Sprintf("needle-svc-%02d", i)
			}
			k := domain.ServiceKey{HostName: hName, Description: sDesc}
			wantSvcLong[k] = svcLong
			wantSvcOut[k] = svcOut
			if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
				HostName:      hName,
				Description:   sDesc,
				Realm:         "All",
				State:         domain.ServiceOK,
				StateType:     domain.StateHard,
				Output:        svcOut,
				LongOutput:    svcLong,
				CheckCommand:  "check_svc_detail",
				SchedulerName: "sched-mut",
				UpdatedAt:     now,
			}); err != nil {
				t.Fatalf("UpsertServiceStatus %v: %v", k, err)
			}
		}

		// GetHost & GetService lossless round-trip.
		for name, wantLong := range wantHostLong {
			got, err := st.GetHost(ctx, name)
			if err != nil {
				t.Fatalf("GetHost %s: %v", name, err)
			}
			if got.LongOutput != wantLong || got.Output != wantHostOut[name] {
				t.Fatalf("GetHost %s output mismatch: longLen=%d/%d outLen=%d/%d",
					name, len(got.LongOutput), len(wantLong), len(got.Output), len(wantHostOut[name]))
			}
		}
		for k, wantLong := range wantSvcLong {
			got, err := st.GetService(ctx, k.HostName, k.Description)
			if err != nil {
				t.Fatalf("GetService %v: %v", k, err)
			}
			if got.LongOutput != wantLong || got.Output != wantSvcOut[k] {
				t.Fatalf("GetService %v output mismatch: longLen=%d/%d outLen=%d/%d",
					k, len(got.LongOutput), len(wantLong), len(got.Output), len(wantSvcOut[k]))
			}
		}

		// LoadRetention lossless round-trip.
		snap, err := st.LoadRetention(ctx, nil)
		if err != nil {
			t.Fatalf("LoadRetention: %v", err)
		}
		if len(snap.Hosts) != count || len(snap.Services) != count {
			t.Fatalf("LoadRetention counts mismatch: hosts=%d svcs=%d", len(snap.Hosts), len(snap.Services))
		}
		for _, h := range snap.Hosts {
			if h.LongOutput != wantHostLong[h.Name] || h.Output != wantHostOut[h.Name] {
				t.Fatalf("LoadRetention host %s mismatch", h.Name)
			}
		}
		for _, svc := range snap.Services {
			k := svc.Key()
			if svc.LongOutput != wantSvcLong[k] || svc.Output != wantSvcOut[k] {
				t.Fatalf("LoadRetention service %v mismatch", k)
			}
		}

		// Query match must search materialized Output even when >1 KiB.
		qHosts, err := st.ListHosts(ctx, store.HostFilter{Query: "needle-host-00", OmitLongOutput: true})
		if err != nil || len(qHosts) != 1 || qHosts[0].Name != "mut-host-00" || qHosts[0].LongOutput != "" {
			t.Fatalf("ListHosts Query on compacted Output failed: len=%d err=%v", len(qHosts), err)
		}
		qSvcs, err := st.ListServices(ctx, store.ServiceFilter{Query: "needle-svc-00", OmitLongOutput: true})
		if err != nil || len(qSvcs) != 1 || qSvcs[0].HostName != "mut-host-00" || qSvcs[0].LongOutput != "" {
			t.Fatalf("ListServices Query on compacted Output failed: len=%d err=%v", len(qSvcs), err)
		}

		// ListHosts / ListServices with OmitLongOutput: false vs true.
		hostsFull, err := st.ListHosts(ctx, store.HostFilter{OmitLongOutput: false})
		if err != nil || len(hostsFull) != count {
			t.Fatalf("ListHosts full mismatch: len=%d err=%v", len(hostsFull), err)
		}
		for _, h := range hostsFull {
			if h.LongOutput != wantHostLong[h.Name] || h.Output != wantHostOut[h.Name] {
				t.Fatalf("ListHosts(OmitLongOutput:false) host %s mismatch", h.Name)
			}
		}
		hostsOmit, err := st.ListHosts(ctx, store.HostFilter{OmitLongOutput: true})
		if err != nil || len(hostsOmit) != count {
			t.Fatalf("ListHosts omit mismatch: len=%d err=%v", len(hostsOmit), err)
		}
		for _, h := range hostsOmit {
			if h.LongOutput != "" || h.Output != wantHostOut[h.Name] {
				t.Fatalf("ListHosts(OmitLongOutput:true) host %s mismatch: longLen=%d outMatch=%v", h.Name, len(h.LongOutput), h.Output == wantHostOut[h.Name])
			}
		}

		svcsFull, err := st.ListServices(ctx, store.ServiceFilter{OmitLongOutput: false})
		if err != nil || len(svcsFull) != count {
			t.Fatalf("ListServices full mismatch: len=%d err=%v", len(svcsFull), err)
		}
		for _, svc := range svcsFull {
			k := svc.Key()
			if svc.LongOutput != wantSvcLong[k] || svc.Output != wantSvcOut[k] {
				t.Fatalf("ListServices(OmitLongOutput:false) service %v mismatch", k)
			}
		}
		svcsOmit, err := st.ListServices(ctx, store.ServiceFilter{OmitLongOutput: true})
		if err != nil || len(svcsOmit) != count {
			t.Fatalf("ListServices omit mismatch: len=%d err=%v", len(svcsOmit), err)
		}
		for _, svc := range svcsOmit {
			k := svc.Key()
			if svc.LongOutput != "" || svc.Output != wantSvcOut[k] {
				t.Fatalf("ListServices(OmitLongOutput:true) service %v mismatch: longLen=%d outMatch=%v", k, len(svc.LongOutput), svc.Output == wantSvcOut[k])
			}
		}

		// Paginated and keyset variants with OmitLongOutput: true.
		paged, ok := st.(store.PaginatedStateStore)
		if !ok {
			t.Fatalf("store %T does not implement store.PaginatedStateStore", st)
		}
		hp, totalH, err := paged.ListHostsPage(ctx, store.HostFilter{Limit: 10, OmitLongOutput: true})
		if err != nil || totalH != count || len(hp) != 10 {
			t.Fatalf("ListHostsPage omit mismatch: len=%d total=%d err=%v", len(hp), totalH, err)
		}
		for _, h := range hp {
			if h.LongOutput != "" || h.Output != wantHostOut[h.Name] {
				t.Fatalf("ListHostsPage(OmitLongOutput:true) host %s mismatch", h.Name)
			}
		}
		sp, totalS, err := paged.ListServicesPage(ctx, store.ServiceFilter{Limit: 10, OmitLongOutput: true})
		if err != nil || totalS != count || len(sp) != 10 {
			t.Fatalf("ListServicesPage omit mismatch: len=%d total=%d err=%v", len(sp), totalS, err)
		}
		for _, svc := range sp {
			if svc.LongOutput != "" || svc.Output != wantSvcOut[svc.Key()] {
				t.Fatalf("ListServicesPage(OmitLongOutput:true) service %v mismatch", svc.Key())
			}
		}

		keyset, ok := st.(store.KeysetStateStore)
		if !ok {
			t.Fatalf("store %T does not implement store.KeysetStateStore", st)
		}
		hk, _, totalHK, err := keyset.ListHostsKeyset(ctx, store.HostFilter{Limit: 10, OmitLongOutput: true})
		if err != nil || totalHK != count || len(hk) != 10 {
			t.Fatalf("ListHostsKeyset omit mismatch: len=%d total=%d err=%v", len(hk), totalHK, err)
		}
		for _, h := range hk {
			if h.LongOutput != "" || h.Output != wantHostOut[h.Name] {
				t.Fatalf("ListHostsKeyset(OmitLongOutput:true) host %s mismatch", h.Name)
			}
		}
		sk, _, totalSK, err := keyset.ListServicesKeyset(ctx, store.ServiceFilter{Limit: 10, OmitLongOutput: true})
		if err != nil || totalSK != count || len(sk) != 10 {
			t.Fatalf("ListServicesKeyset omit mismatch: len=%d total=%d err=%v", len(sk), totalSK, err)
		}
		for _, svc := range sk {
			if svc.LongOutput != "" || svc.Output != wantSvcOut[svc.Key()] {
				t.Fatalf("ListServicesKeyset(OmitLongOutput:true) service %v mismatch", svc.Key())
			}
		}
	})

	t.Run("BrokSidecarsCoalescingAndClear", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		dictStore, ok := st.(store.OutputDictionaryStore)
		if !ok {
			t.Fatalf("store %T does not implement store.OutputDictionaryStore", st)
		}
		batchStore, ok := st.(store.BrokBatchStore)
		if !ok {
			t.Fatalf("store %T does not implement store.BrokBatchStore", st)
		}

		encCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			t.Fatalf("NewCodec: %v", err)
		}
		defer encCodec.Close()

		// Train a shared family dictionary and save it in the store.
		family := outputcodec.FamilyKey(string(domain.ObjectService), "check_storage_detail", "Storage")
		samples := make([][]byte, 24)
		for i := range samples {
			samples[i] = []byte(buildRepeatingCheckOutput(fmt.Sprintf("train-node-%02d", i), i, 60))
		}
		trainedDict, err := outputcodec.TrainDictionary(family, samples)
		if err != nil {
			t.Fatalf("TrainDictionary: %v", err)
		}
		if err := dictStore.SaveOutputDictionary(ctx, trainedDict); err != nil {
			t.Fatalf("SaveOutputDictionary trained: %v", err)
		}
		if err := encCodec.RegisterDictionary(trainedDict); err != nil {
			t.Fatalf("encCodec.RegisterDictionary: %v", err)
		}

		// 1. Standalone Zstd (dictID == 0) via BrokHostStatus & BrokServiceStatus.
		hostStandaloneText := buildRepeatingCheckOutput("brok-h-standalone", 1, 55)
		hostStandaloneSHA := outputcodec.SHA256Hex(hostStandaloneText)
		sdID, hostStandaloneBlob, ok := encCodec.Encode("no-dict-family", hostStandaloneText)
		if !ok || sdID != 0 || len(hostStandaloneBlob) == 0 {
			t.Fatalf("standalone host encode failed: ok=%v dictID=%d len=%d", ok, sdID, len(hostStandaloneBlob))
		}
		svcStandaloneText := buildRepeatingCheckOutput("brok-h-standalone/svc", 2, 55)
		svcStandaloneSHA := outputcodec.SHA256Hex(svcStandaloneText)
		sdID, svcStandaloneBlob, ok := encCodec.Encode("no-dict-family", svcStandaloneText)
		if !ok || sdID != 0 || len(svcStandaloneBlob) == 0 {
			t.Fatalf("standalone svc encode failed: ok=%v dictID=%d len=%d", ok, sdID, len(svcStandaloneBlob))
		}

		hPayload, _ := json.Marshal(domain.HostStatus{
			Name: "brok-h-standalone", Realm: "All", State: domain.HostUp, Output: "out-v1",
			CheckCommand: "check_host_sd", SchedulerName: "sched-brok", UpdatedAt: now,
		})
		sPayload, _ := json.Marshal(domain.ServiceStatus{
			HostName: "brok-h-standalone", Description: "SD", Realm: "All", State: domain.ServiceOK, Output: "svc-out-v1",
			CheckCommand: "check_svc_sd", SchedulerName: "sched-brok", UpdatedAt: now,
		})
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 1, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now, Payload: hPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 0, LongOutputSHA256: hostStandaloneSHA, LongOutputBlob: hostStandaloneBlob,
		}); err != nil {
			t.Fatalf("ApplyBrok host standalone zstd: %v", err)
		}
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 2, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now, Payload: sPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 0, LongOutputSHA256: svcStandaloneSHA, LongOutputBlob: svcStandaloneBlob,
		}); err != nil {
			t.Fatalf("ApplyBrok svc standalone zstd: %v", err)
		}
		if got, err := st.GetHost(ctx, "brok-h-standalone"); err != nil || got.LongOutput != hostStandaloneText {
			t.Fatalf("GetHost standalone zstd mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(hostStandaloneText))
		}
		if got, err := st.GetService(ctx, "brok-h-standalone", "SD"); err != nil || got.LongOutput != svcStandaloneText {
			t.Fatalf("GetService standalone zstd mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(svcStandaloneText))
		}

		// 2. Trained dictionary (dictID > 0) + subsequent unchanged brok preserving LongOutput.
		trainedHostText := buildRepeatingCheckOutput("brok-h-dict", 10, 60)
		trainedHostSHA := outputcodec.SHA256Hex(trainedHostText)
		hDictID, hDictBlob, ok := encCodec.Encode(family, trainedHostText)
		if !ok || hDictID != trainedDict.ID {
			t.Fatalf("dict host encode mismatch: ok=%v gotID=%d wantID=%d", ok, hDictID, trainedDict.ID)
		}
		trainedSvcText := buildRepeatingCheckOutput("brok-h-dict/Storage", 11, 60)
		trainedSvcSHA := outputcodec.SHA256Hex(trainedSvcText)
		sDictID, sDictBlob, ok := encCodec.Encode(family, trainedSvcText)
		if !ok || sDictID != trainedDict.ID {
			t.Fatalf("dict svc encode mismatch: ok=%v gotID=%d wantID=%d", ok, sDictID, trainedDict.ID)
		}

		hDictPayload, _ := json.Marshal(domain.HostStatus{
			Name: "brok-h-dict", Realm: "All", State: domain.HostUp, Output: "dict-v1",
			CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now,
		})
		sDictPayload, _ := json.Marshal(domain.ServiceStatus{
			HostName: "brok-h-dict", Description: "Storage", Realm: "All", State: domain.ServiceOK, Output: "dict-svc-v1",
			CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now,
		})
		if err := batchStore.ApplyBroksBatchWithCursor(ctx, "sched-brok", 1, []domain.Brok{
			{Seq: 3, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now, Payload: hDictPayload,
				LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: hDictID, LongOutputSHA256: trainedHostSHA, LongOutputBlob: hDictBlob},
			{Seq: 4, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now, Payload: sDictPayload,
				LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: sDictID, LongOutputSHA256: trainedSvcSHA, LongOutputBlob: sDictBlob},
		}, 4); err != nil {
			t.Fatalf("ApplyBroksBatchWithCursor dict zstd: %v", err)
		}
		if got, err := st.GetHost(ctx, "brok-h-dict"); err != nil || got.LongOutput != trainedHostText {
			t.Fatalf("GetHost dict zstd mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(trainedHostText))
		}
		if got, err := st.GetService(ctx, "brok-h-dict", "Storage"); err != nil || got.LongOutput != trainedSvcText {
			t.Fatalf("GetService dict zstd mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(trainedSvcText))
		}

		// Subsequent unchanged broks preserve existing LongOutput when hash matches.
		hUnchPayload, _ := json.Marshal(domain.HostStatus{
			Name: "brok-h-dict", Realm: "All", State: domain.HostDown, Output: "dict-v2",
			CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(time.Second),
		})
		sUnchPayload, _ := json.Marshal(domain.ServiceStatus{
			HostName: "brok-h-dict", Description: "Storage", Realm: "All", State: domain.ServiceWarning, Output: "dict-svc-v2",
			CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(time.Second),
		})
		if err := batchStore.ApplyBroksBatchWithCursor(ctx, "sched-brok", 1, []domain.Brok{
			{Seq: 5, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now.Add(time.Second), Payload: hUnchPayload,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: trainedHostSHA},
			{Seq: 6, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now.Add(time.Second), Payload: sUnchPayload,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: trainedSvcSHA},
		}, 6); err != nil {
			t.Fatalf("ApplyBroksBatchWithCursor unchanged: %v", err)
		}
		if got, err := st.GetHost(ctx, "brok-h-dict"); err != nil || got.Output != "dict-v2" || got.LongOutput != trainedHostText {
			t.Fatalf("GetHost unchanged mismatch: err=%v out=%q longLen=%d/%d", err, got.Output, len(got.LongOutput), len(trainedHostText))
		}
		if got, err := st.GetService(ctx, "brok-h-dict", "Storage"); err != nil || got.Output != "dict-svc-v2" || got.LongOutput != trainedSvcText {
			t.Fatalf("GetService unchanged mismatch: err=%v out=%q longLen=%d/%d", err, got.Output, len(got.LongOutput), len(trainedSvcText))
		}

		// 3. Same-batch coalescing: [zstd(seq=10), unchanged(seq=11)] preserves full LongOutput.
		coalHostText := buildRepeatingCheckOutput("brok-h-coal", 21, 58)
		coalHostSHA := outputcodec.SHA256Hex(coalHostText)
		chID, chBlob, ok := encCodec.Encode(family, coalHostText)
		if !ok {
			t.Fatal("coal host encode failed")
		}
		coalSvcText := buildRepeatingCheckOutput("brok-h-coal/Storage", 22, 58)
		coalSvcSHA := outputcodec.SHA256Hex(coalSvcText)
		csID, csBlob, ok := encCodec.Encode(family, coalSvcText)
		if !ok {
			t.Fatal("coal svc encode failed")
		}
		chP1, _ := json.Marshal(domain.HostStatus{Name: "brok-h-coal", Realm: "All", State: domain.HostUp, Output: "coal-1", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now})
		chP2, _ := json.Marshal(domain.HostStatus{Name: "brok-h-coal", Realm: "All", State: domain.HostDown, Output: "coal-2", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(time.Second)})
		csP1, _ := json.Marshal(domain.ServiceStatus{HostName: "brok-h-coal", Description: "Storage", Realm: "All", State: domain.ServiceOK, Output: "coal-s1", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now})
		csP2, _ := json.Marshal(domain.ServiceStatus{HostName: "brok-h-coal", Description: "Storage", Realm: "All", State: domain.ServiceCritical, Output: "coal-s2", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(time.Second)})
		if err := batchStore.ApplyBroksBatchWithCursor(ctx, "sched-brok", 1, []domain.Brok{
			{Seq: 10, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now, Payload: chP1,
				LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: chID, LongOutputSHA256: coalHostSHA, LongOutputBlob: chBlob},
			{Seq: 11, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now.Add(time.Second), Payload: chP2,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: coalHostSHA},
			{Seq: 12, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now, Payload: csP1,
				LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: csID, LongOutputSHA256: coalSvcSHA, LongOutputBlob: csBlob},
			{Seq: 13, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now.Add(time.Second), Payload: csP2,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: coalSvcSHA},
		}, 13); err != nil {
			t.Fatalf("ApplyBroksBatchWithCursor coalesced: %v", err)
		}
		if got, err := st.GetHost(ctx, "brok-h-coal"); err != nil || got.Output != "coal-2" || got.LongOutput != coalHostText {
			t.Fatalf("coalesced host mismatch: err=%v out=%q longLen=%d/%d", err, got.Output, len(got.LongOutput), len(coalHostText))
		}
		if got, err := st.GetService(ctx, "brok-h-coal", "Storage"); err != nil || got.Output != "coal-s2" || got.LongOutput != coalSvcText {
			t.Fatalf("coalesced service mismatch: err=%v out=%q longLen=%d/%d", err, got.Output, len(got.LongOutput), len(coalSvcText))
		}

		// 4. Clearing LongOutput to "" (empty mode, empty LongOutput) clears stored LongOutput.
		chClear, _ := json.Marshal(domain.HostStatus{Name: "brok-h-coal", Realm: "All", State: domain.HostUp, Output: "cleared-h", LongOutput: "", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(2 * time.Second)})
		csClear, _ := json.Marshal(domain.ServiceStatus{HostName: "brok-h-coal", Description: "Storage", Realm: "All", State: domain.ServiceOK, Output: "cleared-s", LongOutput: "", CheckCommand: "check_storage_detail", SchedulerName: "sched-brok", UpdatedAt: now.Add(2 * time.Second)})
		if err := batchStore.ApplyBroksBatchWithCursor(ctx, "sched-brok", 1, []domain.Brok{
			{Seq: 14, Type: domain.BrokHostStatus, Source: "sched-brok", Timestamp: now.Add(2 * time.Second), Payload: chClear},
			{Seq: 15, Type: domain.BrokServiceStatus, Source: "sched-brok", Timestamp: now.Add(2 * time.Second), Payload: csClear},
		}, 15); err != nil {
			t.Fatalf("ApplyBroksBatchWithCursor clear: %v", err)
		}
		if got, err := st.GetHost(ctx, "brok-h-coal"); err != nil || got.Output != "cleared-h" || got.LongOutput != "" {
			t.Fatalf("cleared host expected empty LongOutput, got out=%q longLen=%d err=%v", got.Output, len(got.LongOutput), err)
		}
		if got, err := st.GetService(ctx, "brok-h-coal", "Storage"); err != nil || got.Output != "cleared-s" || got.LongOutput != "" {
			t.Fatalf("cleared service expected empty LongOutput, got out=%q longLen=%d err=%v", got.Output, len(got.LongOutput), err)
		}
	})

	t.Run("SyncSchedulerStatePruning", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		keepLong := buildRepeatingCheckOutput("prune-keep", 1, 60)
		dropLong := buildRepeatingCheckOutput("prune-drop", 2, 60)
		if err := st.SyncSchedulerState(ctx, "sched-prune",
			[]domain.HostStatus{
				{Name: "prune-keep", Realm: "All", State: domain.HostUp, Output: "ok", LongOutput: keepLong, UpdatedAt: now},
				{Name: "prune-drop", Realm: "All", State: domain.HostUp, Output: "ok", LongOutput: dropLong, UpdatedAt: now},
			},
			[]domain.ServiceStatus{
				{HostName: "prune-keep", Description: "S1", Realm: "All", State: domain.ServiceOK, Output: "ok", LongOutput: keepLong, UpdatedAt: now},
				{HostName: "prune-drop", Description: "S2", Realm: "All", State: domain.ServiceOK, Output: "ok", LongOutput: dropLong, UpdatedAt: now},
			},
		); err != nil {
			t.Fatalf("SyncSchedulerState initial: %v", err)
		}

		if err := st.SyncSchedulerState(ctx, "sched-prune",
			[]domain.HostStatus{
				{Name: "prune-keep", Realm: "All", State: domain.HostUp, Output: "ok-2", LongOutput: keepLong, UpdatedAt: now.Add(time.Second)},
			},
			[]domain.ServiceStatus{
				{HostName: "prune-keep", Description: "S1", Realm: "All", State: domain.ServiceOK, Output: "ok-2", LongOutput: keepLong, UpdatedAt: now.Add(time.Second)},
			},
		); err != nil {
			t.Fatalf("SyncSchedulerState prune: %v", err)
		}

		if _, err := st.GetHost(ctx, "prune-drop"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected pruned host ErrNotFound, got %v", err)
		}
		if _, err := st.GetService(ctx, "prune-drop", "S2"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected pruned service ErrNotFound, got %v", err)
		}
		if got, err := st.GetHost(ctx, "prune-keep"); err != nil || got.LongOutput != keepLong {
			t.Fatalf("kept host mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(keepLong))
		}
		if got, err := st.GetService(ctx, "prune-keep", "S1"); err != nil || got.LongOutput != keepLong {
			t.Fatalf("kept service mismatch: err=%v len=%d/%d", err, len(got.LongOutput), len(keepLong))
		}
	})

	t.Run("UnchangedDesyncDoesNotWipeOrPoison", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		// 1. Unchanged on a missing row returns ErrLongOutputDesync and must not insert a poisoned row.
		missingPayload, _ := json.Marshal(domain.HostStatus{
			Name: "desync-missing", Realm: "All", State: domain.HostUp, Output: "up",
			CheckCommand: "check_desync", SchedulerName: "sched-d", UpdatedAt: now,
		})
		err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 1, Type: domain.BrokHostStatus, Source: "sched-d", Timestamp: now, Payload: missingPayload,
			LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: outputcodec.SHA256Hex("missing"),
		})
		if !errors.Is(err, store.ErrLongOutputDesync) {
			t.Fatalf("expected ErrLongOutputDesync on missing host row, got %v", err)
		}
		if _, gerr := st.GetHost(ctx, "desync-missing"); !errors.Is(gerr, store.ErrNotFound) {
			t.Fatalf("missing host row must not be inserted on desync, got err=%v", gerr)
		}

		// 2. Unchanged with mismatched SHA returns ErrLongOutputDesync and preserves existing LongOutput.
		origLong := buildRepeatingCheckOutput("desync-exist", 3, 45)
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{
			Name: "desync-exist", Realm: "All", State: domain.HostUp, Output: "orig",
			LongOutput: origLong, CheckCommand: "check_desync", SchedulerName: "sched-d", UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertHostStatus desync-exist: %v", err)
		}
		mismatchPayload, _ := json.Marshal(domain.HostStatus{
			Name: "desync-exist", Realm: "All", State: domain.HostDown, Output: "down",
			CheckCommand: "check_desync", SchedulerName: "sched-d", UpdatedAt: now.Add(time.Second),
		})
		err = st.ApplyBrok(ctx, domain.Brok{
			Seq: 2, Type: domain.BrokHostStatus, Source: "sched-d", Timestamp: now.Add(time.Second), Payload: mismatchPayload,
			LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: outputcodec.SHA256Hex("different-payload"),
		})
		if !errors.Is(err, store.ErrLongOutputDesync) {
			t.Fatalf("expected ErrLongOutputDesync on SHA mismatch, got %v", err)
		}
		got, gerr := st.GetHost(ctx, "desync-exist")
		if gerr != nil || got.LongOutput != origLong {
			t.Fatalf("existing LongOutput must be preserved on desync: err=%v len=%d/%d", gerr, len(got.LongOutput), len(origLong))
		}
	})

	t.Run("CrossFamilyAndCrossRealmDictIDRejected", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		dictStore, ok := st.(store.OutputDictionaryStore)
		if !ok {
			t.Fatalf("store %T does not implement store.OutputDictionaryStore", st)
		}
		encCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer encCodec.Close()

		famEU := outputcodec.FamilyKeyForRealm("EU", string(domain.ObjectHost), "check_cf", "")
		samples := make([][]byte, 20)
		for i := range samples {
			samples[i] = []byte(buildRepeatingCheckOutput(fmt.Sprintf("eu-%02d", i), i, 55))
		}
		dictEU, err := outputcodec.TrainDictionary(famEU, samples)
		if err != nil {
			t.Fatalf("TrainDictionary: %v", err)
		}
		if err := dictStore.SaveOutputDictionary(ctx, dictEU); err != nil {
			t.Fatalf("SaveOutputDictionary: %v", err)
		}
		if err := encCodec.RegisterDictionary(dictEU); err != nil {
			t.Fatalf("RegisterDictionary: %v", err)
		}

		txt := buildRepeatingCheckOutput("eu-01", 1, 55)
		dID, blob, ok := encCodec.Encode(famEU, txt)
		if !ok || dID != dictEU.ID {
			t.Fatalf("encode failed: ok=%v id=%d want=%d", ok, dID, dictEU.ID)
		}

		// Wrong realm (US vs EU).
		usPayload, _ := json.Marshal(domain.HostStatus{
			Name: "us-node", Realm: "US", State: domain.HostUp, Output: "ok",
			CheckCommand: "check_cf", SchedulerName: "sched-cf", UpdatedAt: now,
		})
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 1, Type: domain.BrokHostStatus, Source: "sched-cf", Timestamp: now, Payload: usPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: dID, LongOutputSHA256: outputcodec.SHA256Hex(txt), LongOutputBlob: blob,
		}); err == nil {
			t.Fatal("expected cross-realm dict_id rejection")
		}

		// Wrong command family in same realm.
		otherCmdPayload, _ := json.Marshal(domain.HostStatus{
			Name: "eu-other", Realm: "EU", State: domain.HostUp, Output: "ok",
			CheckCommand: "check_other_cmd", SchedulerName: "sched-cf", UpdatedAt: now,
		})
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 2, Type: domain.BrokHostStatus, Source: "sched-cf", Timestamp: now, Payload: otherCmdPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: dID, LongOutputSHA256: outputcodec.SHA256Hex(txt), LongOutputBlob: blob,
		}); err == nil {
			t.Fatal("expected cross-family dict_id rejection")
		}
	})

	t.Run("InvalidModeAndCorruptBlobRejected", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		hPayload, _ := json.Marshal(domain.HostStatus{
			Name: "bad-brok-host", Realm: "All", State: domain.HostUp, Output: "ok",
			CheckCommand: "check_bad", SchedulerName: "sched-bad", UpdatedAt: now,
		})
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 1, Type: domain.BrokHostStatus, Source: "sched-bad", Timestamp: now, Payload: hPayload,
			LongOutputMode: "bogus_mode", LongOutputSHA256: outputcodec.SHA256Hex("x"),
		}); err == nil {
			t.Fatal("expected unknown LongOutputMode to be rejected")
		}
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 2, Type: domain.BrokHostStatus, Source: "sched-bad", Timestamp: now, Payload: hPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 0, LongOutputSHA256: outputcodec.SHA256Hex("x"), LongOutputBlob: []byte("not-a-zstd-frame"),
		}); err == nil {
			t.Fatal("expected corrupt zstd blob to be rejected")
		}
		// Standalone frame submitted with mismatched nonzero dictID must fail.
		encCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer encCodec.Close()
		_, standaloneBlob, ok := encCodec.Encode("cmd:check_bad", buildRepeatingCheckOutput("bad-h", 1, 45))
		if !ok {
			t.Fatal("encode standalone failed")
		}
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 3, Type: domain.BrokHostStatus, Source: "sched-bad", Timestamp: now, Payload: hPayload,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: 55555, LongOutputSHA256: outputcodec.SHA256Hex("x"), LongOutputBlob: standaloneBlob,
		}); err == nil {
			t.Fatal("expected dictID mismatch against frame header to be rejected")
		}
	})

	t.Run("DeleteOutputDictionaryAndRetentionStats", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		dictStore, ok := st.(store.OutputDictionaryStore)
		if !ok {
			t.Fatalf("store %T does not implement store.OutputDictionaryStore", st)
		}
		statsStore, ok := st.(store.MaintenanceStore)
		if !ok {
			t.Fatalf("store %T does not implement store.MaintenanceStore", st)
		}
		if err := dictStore.DeleteOutputDictionary(ctx, 777777); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("DeleteOutputDictionary missing expected ErrNotFound, got %v", err)
		}

		// Save an unused dictionary and confirm stats count + delete success.
		unusedBytes := []byte("unused-dict-bytes-for-delete-contract-test-0123456789")
		unusedDict := outputcodec.Dictionary{
			ID:            61001,
			FamilyKey:     "cmd:check_del_unused",
			Kind:          outputcodec.DictKindRaw,
			ContentSHA256: outputcodec.SHA256Hex(string(unusedBytes)),
			Bytes:         unusedBytes,
			SampleCount:   4,
			CreatedAt:     now,
			LastUsedAt:    now,
		}
		if err := dictStore.SaveOutputDictionary(ctx, unusedDict); err != nil {
			t.Fatalf("SaveOutputDictionary unused: %v", err)
		}
		rStats, err := statsStore.GetRetentionStats(ctx)
		if err != nil {
			t.Fatalf("GetRetentionStats: %v", err)
		}
		if rStats.OutputDictionaryRows < 1 {
			t.Fatalf("expected OutputDictionaryRows >= 1, got %d", rStats.OutputDictionaryRows)
		}
		if err := dictStore.DeleteOutputDictionary(ctx, unusedDict.ID); err != nil {
			t.Fatalf("DeleteOutputDictionary unused: %v", err)
		}

		// Train an in-use dictionary and verify deleting it returns ErrConflict.
		fam := outputcodec.FamilyKey(string(domain.ObjectHost), "check_del_used", "")
		samples := make([][]byte, 20)
		for i := range samples {
			samples[i] = []byte(buildRepeatingCheckOutput(fmt.Sprintf("used-%02d", i), i, 55))
		}
		usedDict, err := outputcodec.TrainDictionary(fam, samples)
		if err != nil {
			t.Fatalf("TrainDictionary used: %v", err)
		}
		if err := dictStore.SaveOutputDictionary(ctx, usedDict); err != nil {
			t.Fatalf("SaveOutputDictionary used: %v", err)
		}
		encCodec, err := outputcodec.NewCodec(outputcodec.CodecOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer encCodec.Close()
		if err := encCodec.RegisterDictionary(usedDict); err != nil {
			t.Fatal(err)
		}
		txt := buildRepeatingCheckOutput("used-01", 1, 55)
		dID, blob, ok := encCodec.Encode(fam, txt)
		if !ok || dID != usedDict.ID {
			t.Fatalf("encode used failed: ok=%v id=%d want=%d", ok, dID, usedDict.ID)
		}
		p, _ := json.Marshal(domain.HostStatus{
			Name: "used-host", Realm: "All", State: domain.HostUp, Output: "ok",
			CheckCommand: "check_del_used", SchedulerName: "sched-del", UpdatedAt: now,
		})
		if err := st.ApplyBrok(ctx, domain.Brok{
			Seq: 1, Type: domain.BrokHostStatus, Source: "sched-del", Timestamp: now, Payload: p,
			LongOutputMode: domain.BrokLongOutputZstd, LongOutputDictID: dID, LongOutputSHA256: outputcodec.SHA256Hex(txt), LongOutputBlob: blob,
		}); err != nil {
			t.Fatalf("ApplyBrok used: %v", err)
		}
		if err := dictStore.DeleteOutputDictionary(ctx, usedDict.ID); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("expected ErrConflict deleting in-use dict %d, got %v", usedDict.ID, err)
		}
	})

	t.Run("ConcurrentDictPruneVsWrite", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		fam := outputcodec.FamilyKey(string(domain.ObjectHost), "check_race_dict", "")
		samples := make([][]byte, 20)
		for i := range samples {
			samples[i] = []byte(buildRepeatingCheckOutput(fmt.Sprintf("race-dict-%02d", i), i, 55))
		}
		dict, err := outputcodec.TrainDictionary(fam, samples)
		if err != nil {
			t.Fatalf("TrainDictionary: %v", err)
		}
		if err := st.SaveOutputDictionary(ctx, dict); err != nil {
			t.Fatalf("SaveOutputDictionary: %v", err)
		}
		if cp, ok := st.(store.OutputCodecProvider); ok && cp.OutputCodec() != nil {
			if err := cp.OutputCodec().RegisterDictionary(dict); err != nil {
				t.Fatalf("RegisterDictionary: %v", err)
			}
		}

		// Race DeleteOutputDictionary against concurrent UpsertHostStatus writes that may
		// encode with dict. Every committed host MUST decode losslessly with zero dangling FKs.
		const workers = 6
		const iters = 8
		var wg sync.WaitGroup
		errCh := make(chan error, workers*iters+4)

		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				if derr := st.DeleteOutputDictionary(ctx, dict.ID); derr != nil &&
					!errors.Is(derr, store.ErrConflict) && !errors.Is(derr, store.ErrNotFound) {
					errCh <- fmt.Errorf("unexpected DeleteOutputDictionary error: %w", derr)
				}
			}
		}()

		for w := range workers {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := range iters {
					name := fmt.Sprintf("race-host-%d-%d", worker, i)
					txt := buildRepeatingCheckOutput(name, worker*100+i, 55)
					uerr := st.UpsertHostStatus(ctx, domain.HostStatus{
						Name:          name,
						Realm:         "All",
						State:         domain.HostUp,
						Output:        "OK",
						LongOutput:    txt,
						CheckCommand:  "check_race_dict",
						SchedulerName: "sched-race",
						UpdatedAt:     now,
					})
					if uerr != nil && !errors.Is(uerr, store.ErrLongOutputDesync) {
						errCh <- fmt.Errorf("unexpected UpsertHostStatus(%s) error: %w", name, uerr)
						continue
					}
					if uerr == nil {
						got, gerr := st.GetHost(ctx, name)
						if gerr != nil {
							errCh <- fmt.Errorf("GetHost(%s) failed after commit: %w", name, gerr)
							continue
						}
						if got.LongOutput != txt {
							errCh <- fmt.Errorf("GetHost(%s) decoded length %d != %d", name, len(got.LongOutput), len(txt))
						}
					}
				}
			}(w)
		}
		wg.Wait()
		close(errCh)
		for e := range errCh {
			t.Fatal(e)
		}
	})

	t.Run("IntraBatchDesyncNotMasked", func(t *testing.T) {
		ctx := context.Background()
		st := open(t)
		now := time.Now().UTC().Truncate(time.Microsecond)

		origLong := buildRepeatingCheckOutput("mask-host", 1, 50)
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{
			Name: "mask-host", Realm: "All", State: domain.HostUp, Output: "orig",
			LongOutput: origLong, CheckCommand: "check_mask", SchedulerName: "sched-mask", UpdatedAt: now,
		}); err != nil {
			t.Fatalf("UpsertHostStatus orig: %v", err)
		}

		// Case 1: clear -> unchanged(origHash) in same batch must fail with ErrLongOutputDesync.
		pClear, _ := json.Marshal(domain.HostStatus{Name: "mask-host", Realm: "All", State: domain.HostUp, Output: "cleared", LongOutput: "", CheckCommand: "check_mask", SchedulerName: "sched-mask", UpdatedAt: now.Add(time.Second)})
		pUnch, _ := json.Marshal(domain.HostStatus{Name: "mask-host", Realm: "All", State: domain.HostUp, Output: "unch", CheckCommand: "check_mask", SchedulerName: "sched-mask", UpdatedAt: now.Add(2 * time.Second)})
		err := st.ApplyBroksBatchWithCursor(ctx, "sched-mask", 1, []domain.Brok{
			{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-mask", Timestamp: now.Add(time.Second), Payload: pClear},
			{Seq: 2, Type: domain.BrokHostStatus, Source: "sched-mask", Timestamp: now.Add(2 * time.Second), Payload: pUnch,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: outputcodec.SHA256Hex(origLong)},
		}, 2)
		if !errors.Is(err, store.ErrLongOutputDesync) {
			t.Fatalf("clear->unchanged expected ErrLongOutputDesync, got %v", err)
		}

		// Case 2: unchanged(badHash) -> plaintext(newLong) in same batch must NOT mask the desync!
		pBadUnch, _ := json.Marshal(domain.HostStatus{Name: "mask-host", Realm: "All", State: domain.HostUp, Output: "bad-unch", CheckCommand: "check_mask", SchedulerName: "sched-mask", UpdatedAt: now.Add(3 * time.Second)})
		pOverwrite, _ := json.Marshal(domain.HostStatus{Name: "mask-host", Realm: "All", State: domain.HostUp, Output: "overwrite", LongOutput: "new-long-text", CheckCommand: "check_mask", SchedulerName: "sched-mask", UpdatedAt: now.Add(4 * time.Second)})
		err = st.ApplyBroksBatchWithCursor(ctx, "sched-mask", 1, []domain.Brok{
			{Seq: 3, Type: domain.BrokHostStatus, Source: "sched-mask", Timestamp: now.Add(3 * time.Second), Payload: pBadUnch,
				LongOutputMode: domain.BrokLongOutputUnchanged, LongOutputSHA256: outputcodec.SHA256Hex("wrong-hash")},
			{Seq: 4, Type: domain.BrokHostStatus, Source: "sched-mask", Timestamp: now.Add(4 * time.Second), Payload: pOverwrite},
		}, 4)
		if !errors.Is(err, store.ErrLongOutputDesync) {
			t.Fatalf("unchanged(bad)->overwrite expected ErrLongOutputDesync, got %v", err)
		}
		got, gerr := st.GetHost(ctx, "mask-host")
		if gerr != nil || got.LongOutput != origLong {
			t.Fatalf("failed intra-batch desync must preserve original host state, err=%v len=%d/%d", gerr, len(got.LongOutput), len(origLong))
		}
	})
}
