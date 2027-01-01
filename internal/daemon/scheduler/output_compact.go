// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/outputcodec"
	"github.com/cepalle/fushinban/internal/rpc"
)

const (
	dictSyncInterval     = 30 * time.Second
	dictSyncTimeout      = 5 * time.Second
	dictFetchByIDTimeout = 2 * time.Second
	dictSyncWarnInterval = 2 * time.Minute
)

type lastBrokLongMeta struct {
	sha256 string
	dictID int32
}

type outputMeta struct {
	checkCommand string
	realm        string
	sha256       string
	dictID       int32
}

// storedLongOutput holds a clipped Zstd blob (zero GC pointers) for payloads >= 1 KiB,
// or CompactText for intermediate payloads (512..1023 B).
type storedLongOutput struct {
	sha256  string
	origLen int
	dictID  int32
	blob    []byte
	compact outputcodec.CompactText
}

func (s storedLongOutput) isStored() bool {
	return len(s.blob) > 0 || s.compact.IsCompacted()
}

func (s storedLongOutput) privateBytes() int {
	if len(s.blob) > 0 {
		return len(s.blob)
	}
	return s.compact.PrivateBytes()
}

type precomputedResult struct {
	outRaw     string
	longRaw    string
	outCompact outputcodec.CompactText
	longStored storedLongOutput
	longSHA    string
	reusedLong bool
}

type initialSyncJob struct {
	payload   domain.InitialSyncPayload
	hostOuts  []outputcodec.CompactText
	svcOuts   []outputcodec.CompactText
	hostLongs []storedLongOutput
	svcLongs  []storedLongOutput
}

func (d *Daemon) precomputeOutputs(hostHint, objType, realm, checkCmd, svcDesc, prevSHA string, prevDictID int32, output, longOutput string) precomputedResult {
	pre := precomputedResult{
		outRaw:  output,
		longRaw: longOutput,
	}
	if d.opts.DisableOutputMutualization {
		return pre
	}
	if len(output) >= outputcodec.MinCompactOutputBytes {
		pre.outCompact = outputcodec.CompactWithMin(output, hostHint, outputcodec.MinCompactOutputBytes)
	}
	if len(longOutput) >= outputcodec.MinCompressBytes {
		sha := outputcodec.SHA256Hex(longOutput)
		pre.longSHA = sha
		if d.outputCodec != nil {
			family := outputcodec.FamilyKeyForRealm(realm, objType, checkCmd, svcDesc)
			activeDictID := d.outputCodec.ActiveDictID(family)
			if prevSHA != "" && prevSHA == sha && prevDictID == activeDictID {
				pre.reusedLong = true
				return pre
			}
			if dictID, blob, ok := d.outputCodec.Encode(family, longOutput); ok {
				pre.longStored = storedLongOutput{
					sha256:  sha,
					origLen: len(longOutput),
					dictID:  dictID,
					blob:    blob,
				}
				return pre
			}
		}
		return pre
	}
	if len(longOutput) >= outputcodec.MinCompactBytes {
		c := outputcodec.Compact(longOutput, hostHint)
		if c.IsCompacted() {
			pre.longStored = storedLongOutput{
				origLen: len(longOutput),
				compact: c,
			}
		}
	}
	return pre
}

func (d *Daemon) precomputeCheckResults(results []domain.CheckResult) []precomputedResult {
	if len(results) == 0 || d.opts.DisableOutputMutualization {
		return nil
	}
	anyCandidate := false
	for i := range results {
		r := &results[i]
		if len(r.Output) >= outputcodec.MinCompactOutputBytes || len(r.LongOutput) >= outputcodec.MinCompactBytes {
			anyCandidate = true
			break
		}
	}
	if !anyCandidate {
		return nil
	}
	type lookup struct {
		meta outputMeta
		ok   bool
	}
	lookups := make([]lookup, len(results))
	d.outputMetaMu.RLock()
	for i := range results {
		r := &results[i]
		if len(r.LongOutput) < outputcodec.MinCompressBytes {
			continue
		}
		if r.ObjectType == domain.ObjectHost {
			m, ok := d.hostOutMeta[r.HostName]
			lookups[i] = lookup{meta: m, ok: ok}
		} else {
			m, ok := d.svcOutMeta[domain.ServiceKey{HostName: r.HostName, Description: r.ServiceDesc}]
			lookups[i] = lookup{meta: m, ok: ok}
		}
	}
	d.outputMetaMu.RUnlock()

	out := make([]precomputedResult, len(results))
	for i := range results {
		r := &results[i]
		objType := string(r.ObjectType)
		if objType == "" {
			objType = string(domain.ObjectService)
		}
		m := lookups[i].meta
		out[i] = d.precomputeOutputs(r.HostName, objType, m.realm, m.checkCommand, r.ServiceDesc, m.sha256, m.dictID, r.Output, r.LongOutput)
	}
	return out
}

func (d *Daemon) precomputeRetentionOutputs(
	hydrated *domain.RetentionSnapshot,
	taken *takeover,
) (retHost map[string]precomputedResult, retSvc map[domain.ServiceKey]precomputedResult, takenHost map[string]precomputedResult, takenSvc map[domain.ServiceKey]precomputedResult) {
	if d.opts.DisableOutputMutualization {
		return nil, nil, nil, nil
	}
	if hydrated != nil {
		hasHostSC := len(hydrated.HostLongSidecars) == len(hydrated.Hosts)
		if len(hydrated.Hosts) > 0 {
			retHost = make(map[string]precomputedResult, len(hydrated.Hosts))
			for i := range hydrated.Hosts {
				h := &hydrated.Hosts[i]
				if hasHostSC {
					sc := hydrated.HostLongSidecars[i]
					if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && outputcodec.ValidateZstdFrame(sc.Blob, sc.DictID) == nil {
						pre := precomputedResult{
							outRaw:  h.Output,
							longRaw: h.LongOutput,
							longSHA: sc.SHA256,
							longStored: storedLongOutput{
								sha256: sc.SHA256,
								dictID: sc.DictID,
								blob:   bytes.Clone(sc.Blob),
							},
						}
						if len(h.Output) >= outputcodec.MinCompactOutputBytes {
							pre.outCompact = outputcodec.CompactWithMin(h.Output, h.Name, outputcodec.MinCompactOutputBytes)
						}
						retHost[h.Name] = pre
						continue
					}
				}
				retHost[h.Name] = d.precomputeOutputs(h.Name, string(domain.ObjectHost), h.Realm, h.CheckCommand, "", "", -1, h.Output, h.LongOutput)
			}
		}
		hasSvcSC := len(hydrated.ServiceLongSidecars) == len(hydrated.Services)
		if len(hydrated.Services) > 0 {
			retSvc = make(map[domain.ServiceKey]precomputedResult, len(hydrated.Services))
			for i := range hydrated.Services {
				s := &hydrated.Services[i]
				k := s.Key()
				if hasSvcSC {
					sc := hydrated.ServiceLongSidecars[i]
					if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && outputcodec.ValidateZstdFrame(sc.Blob, sc.DictID) == nil {
						pre := precomputedResult{
							outRaw:  s.Output,
							longRaw: s.LongOutput,
							longSHA: sc.SHA256,
							longStored: storedLongOutput{
								sha256: sc.SHA256,
								dictID: sc.DictID,
								blob:   bytes.Clone(sc.Blob),
							},
						}
						if len(s.Output) >= outputcodec.MinCompactOutputBytes {
							pre.outCompact = outputcodec.CompactWithMin(s.Output, s.HostName, outputcodec.MinCompactOutputBytes)
						}
						retSvc[k] = pre
						continue
					}
				}
				retSvc[k] = d.precomputeOutputs(s.HostName, string(domain.ObjectService), s.Realm, s.CheckCommand, s.Description, "", -1, s.Output, s.LongOutput)
			}
		}
	}
	if taken != nil {
		if len(taken.hosts) > 0 {
			takenHost = make(map[string]precomputedResult, len(taken.hosts))
			for name, h := range taken.hosts {
				if h != nil {
					takenHost[name] = d.precomputeOutputs(name, string(domain.ObjectHost), h.Realm, h.CheckCommand, "", "", -1, h.Output, h.LongOutput)
				}
			}
		}
		if len(taken.services) > 0 {
			takenSvc = make(map[domain.ServiceKey]precomputedResult, len(taken.services))
			for k, s := range taken.services {
				if s != nil {
					takenSvc[k] = d.precomputeOutputs(s.HostName, string(domain.ObjectService), s.Realm, s.CheckCommand, s.Description, "", -1, s.Output, s.LongOutput)
				}
			}
		}
	}
	return retHost, retSvc, takenHost, takenSvc
}

func (d *Daemon) syncOutputMetaLocked(newHostCfg map[string]domain.Host, newSvcCfg map[domain.ServiceKey]domain.Service) {
	d.outputMetaMu.Lock()
	hostMeta := make(map[string]outputMeta, len(newHostCfg))
	for name, cfg := range newHostCfg {
		m := outputMeta{checkCommand: cfg.CheckCommand, realm: cfg.Realm, dictID: -1}
		if sl, ok := d.hostLongOutputs[name]; ok {
			m.sha256 = sl.sha256
			if len(sl.blob) > 0 {
				m.dictID = sl.dictID
			}
		}
		hostMeta[name] = m
	}
	svcMeta := make(map[domain.ServiceKey]outputMeta, len(newSvcCfg))
	for k, cfg := range newSvcCfg {
		m := outputMeta{checkCommand: cfg.CheckCommand, realm: cfg.Realm, dictID: -1}
		if sl, ok := d.svcLongOutputs[k]; ok {
			m.sha256 = sl.sha256
			if len(sl.blob) > 0 {
				m.dictID = sl.dictID
			}
		}
		svcMeta[k] = m
	}
	d.hostOutMeta = hostMeta
	d.svcOutMeta = svcMeta
	d.outputMetaMu.Unlock()
}

func (d *Daemon) clearHostOutputsLocked(name string) {
	delete(d.hostOutputs, name)
	delete(d.hostLongOutputs, name)
	d.outputMetaMu.Lock()
	if m, ok := d.hostOutMeta[name]; ok {
		m.sha256 = ""
		m.dictID = -1
		d.hostOutMeta[name] = m
	}
	d.outputMetaMu.Unlock()
	d.brokMetaMu.Lock()
	delete(d.hostLastBrokLong, name)
	d.brokMetaMu.Unlock()
}

func (d *Daemon) clearSvcOutputsLocked(key domain.ServiceKey) {
	delete(d.svcOutputs, key)
	delete(d.svcLongOutputs, key)
	d.outputMetaMu.Lock()
	if m, ok := d.svcOutMeta[key]; ok {
		m.sha256 = ""
		m.dictID = -1
		d.svcOutMeta[key] = m
	}
	d.outputMetaMu.Unlock()
	d.brokMetaMu.Lock()
	delete(d.svcLastBrokLong, key)
	d.brokMetaMu.Unlock()
}

func (d *Daemon) clearCompactedOutputsLocked() {
	d.hostOutputs = make(map[string]outputcodec.CompactText)
	d.hostLongOutputs = make(map[string]storedLongOutput)
	d.svcOutputs = make(map[domain.ServiceKey]outputcodec.CompactText)
	d.svcLongOutputs = make(map[domain.ServiceKey]storedLongOutput)
	d.outputMetaMu.Lock()
	d.hostOutMeta = make(map[string]outputMeta)
	d.svcOutMeta = make(map[domain.ServiceKey]outputMeta)
	d.outputMetaMu.Unlock()
}

func (d *Daemon) clearLastBrokLongLocked() {
	d.brokMetaMu.Lock()
	d.hostLastBrokLong = make(map[string]lastBrokLongMeta)
	d.svcLastBrokLong = make(map[domain.ServiceKey]lastBrokLongMeta)
	d.brokMetaMu.Unlock()
}

func (d *Daemon) storeHostOutputsLocked(name string, st *domain.HostStatus, pre *precomputedResult, outputMutated bool) {
	if st == nil {
		return
	}
	if pre == nil || outputMutated || st.Output != pre.outRaw {
		delete(d.hostOutputs, name)
	} else if pre.outCompact.IsCompacted() {
		d.hostOutputs[name] = pre.outCompact
		st.Output = ""
	} else {
		delete(d.hostOutputs, name)
	}

	if pre == nil || st.LongOutput != pre.longRaw {
		if _, had := d.hostLongOutputs[name]; had {
			delete(d.hostLongOutputs, name)
			d.outputMetaMu.Lock()
			if m, ok := d.hostOutMeta[name]; ok {
				m.sha256 = ""
				m.dictID = -1
				d.hostOutMeta[name] = m
			}
			d.outputMetaMu.Unlock()
		}
		return
	}

	if pre.reusedLong {
		if cur, ok := d.hostLongOutputs[name]; ok && cur.sha256 == pre.longSHA && len(cur.blob) > 0 {
			st.LongOutput = ""
			return
		}
		// Concurrent change invalidated the reused blob; retain inline plaintext with its SHA.
		d.hostLongOutputs[name] = storedLongOutput{sha256: pre.longSHA, origLen: len(st.LongOutput)}
		d.outputMetaMu.Lock()
		if m, ok := d.hostOutMeta[name]; ok {
			m.sha256 = pre.longSHA
			m.dictID = -1
			d.hostOutMeta[name] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if pre.longStored.isStored() {
		d.hostLongOutputs[name] = pre.longStored
		st.LongOutput = ""
		metaDictID := int32(-1)
		if len(pre.longStored.blob) > 0 {
			metaDictID = pre.longStored.dictID
		}
		d.outputMetaMu.Lock()
		if m, ok := d.hostOutMeta[name]; ok {
			m.sha256 = pre.longSHA
			m.dictID = metaDictID
			d.hostOutMeta[name] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if pre.longSHA != "" {
		d.hostLongOutputs[name] = storedLongOutput{sha256: pre.longSHA, origLen: len(st.LongOutput)}
		d.outputMetaMu.Lock()
		if m, ok := d.hostOutMeta[name]; ok {
			m.sha256 = pre.longSHA
			m.dictID = -1
			d.hostOutMeta[name] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if _, had := d.hostLongOutputs[name]; had {
		delete(d.hostLongOutputs, name)
		d.outputMetaMu.Lock()
		if m, ok := d.hostOutMeta[name]; ok {
			m.sha256 = ""
			m.dictID = -1
			d.hostOutMeta[name] = m
		}
		d.outputMetaMu.Unlock()
	}
}

func (d *Daemon) storeSvcOutputsLocked(key domain.ServiceKey, st *domain.ServiceStatus, pre *precomputedResult, outputMutated bool) {
	if st == nil {
		return
	}
	if pre == nil || outputMutated || st.Output != pre.outRaw {
		delete(d.svcOutputs, key)
	} else if pre.outCompact.IsCompacted() {
		d.svcOutputs[key] = pre.outCompact
		st.Output = ""
	} else {
		delete(d.svcOutputs, key)
	}

	if pre == nil || st.LongOutput != pre.longRaw {
		if _, had := d.svcLongOutputs[key]; had {
			delete(d.svcLongOutputs, key)
			d.outputMetaMu.Lock()
			if m, ok := d.svcOutMeta[key]; ok {
				m.sha256 = ""
				m.dictID = -1
				d.svcOutMeta[key] = m
			}
			d.outputMetaMu.Unlock()
		}
		return
	}

	if pre.reusedLong {
		if cur, ok := d.svcLongOutputs[key]; ok && cur.sha256 == pre.longSHA && len(cur.blob) > 0 {
			st.LongOutput = ""
			return
		}
		d.svcLongOutputs[key] = storedLongOutput{sha256: pre.longSHA, origLen: len(st.LongOutput)}
		d.outputMetaMu.Lock()
		if m, ok := d.svcOutMeta[key]; ok {
			m.sha256 = pre.longSHA
			m.dictID = -1
			d.svcOutMeta[key] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if pre.longStored.isStored() {
		d.svcLongOutputs[key] = pre.longStored
		st.LongOutput = ""
		metaDictID := int32(-1)
		if len(pre.longStored.blob) > 0 {
			metaDictID = pre.longStored.dictID
		}
		d.outputMetaMu.Lock()
		if m, ok := d.svcOutMeta[key]; ok {
			m.sha256 = pre.longSHA
			m.dictID = metaDictID
			d.svcOutMeta[key] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if pre.longSHA != "" {
		d.svcLongOutputs[key] = storedLongOutput{sha256: pre.longSHA, origLen: len(st.LongOutput)}
		d.outputMetaMu.Lock()
		if m, ok := d.svcOutMeta[key]; ok {
			m.sha256 = pre.longSHA
			m.dictID = -1
			d.svcOutMeta[key] = m
		}
		d.outputMetaMu.Unlock()
		return
	}

	if _, had := d.svcLongOutputs[key]; had {
		delete(d.svcLongOutputs, key)
		d.outputMetaMu.Lock()
		if m, ok := d.svcOutMeta[key]; ok {
			m.sha256 = ""
			m.dictID = -1
			d.svcOutMeta[key] = m
		}
		d.outputMetaMu.Unlock()
	}
}

func (d *Daemon) decodeStoredLong(s storedLongOutput) string {
	if len(s.blob) > 0 {
		if d.outputCodec == nil {
			d.logger.Error("cannot decode stored long_output: codec unavailable", "dict_id", s.dictID)
			return ""
		}
		decoded, err := d.outputCodec.DecodeCached(s.dictID, s.blob)
		if err != nil {
			if s.dictID > 0 {
				d.triggerDictSync()
			}
			d.statErrors.Add(1)
			d.logger.Warn("stored long_output dict cache miss or decode failure", "dict_id", s.dictID, "err", err)
			return ""
		}
		return decoded
	}
	if s.compact.IsCompacted() {
		return s.compact.String()
	}
	return ""
}

func (d *Daemon) hostOutputLocked(name string, st *domain.HostStatus) string {
	if st == nil {
		return ""
	}
	if st.Output != "" {
		return st.Output
	}
	if c, ok := d.hostOutputs[name]; ok && !c.IsEmpty() {
		return c.String()
	}
	return ""
}

func (d *Daemon) svcOutputLocked(key domain.ServiceKey, st *domain.ServiceStatus) string {
	if st == nil {
		return ""
	}
	if st.Output != "" {
		return st.Output
	}
	if c, ok := d.svcOutputs[key]; ok && !c.IsEmpty() {
		return c.String()
	}
	return ""
}

func (d *Daemon) materializedHostCopyLocked(st *domain.HostStatus, wantOut, wantLong bool) *domain.HostStatus {
	if st == nil || (!wantOut && !wantLong) {
		return st
	}
	oc, hasOut := d.hostOutputs[st.Name]
	sl, hasLong := d.hostLongOutputs[st.Name]
	needOut := wantOut && hasOut && st.Output == "" && !oc.IsEmpty()
	needLong := wantLong && hasLong && st.LongOutput == "" && sl.isStored()
	if !needOut && !needLong {
		return st
	}
	cp := *st
	if needOut {
		cp.Output = oc.String()
	}
	if needLong {
		cp.LongOutput = d.decodeStoredLong(sl)
	}
	return &cp
}

func (d *Daemon) materializedSvcCopyLocked(st *domain.ServiceStatus, wantOut, wantLong bool) *domain.ServiceStatus {
	if st == nil || (!wantOut && !wantLong) {
		return st
	}
	key := st.Key()
	oc, hasOut := d.svcOutputs[key]
	sl, hasLong := d.svcLongOutputs[key]
	needOut := wantOut && hasOut && st.Output == "" && !oc.IsEmpty()
	needLong := wantLong && hasLong && st.LongOutput == "" && sl.isStored()
	if !needOut && !needLong {
		return st
	}
	cp := *st
	if needOut {
		cp.Output = oc.String()
	}
	if needLong {
		cp.LongOutput = d.decodeStoredLong(sl)
	}
	return &cp
}

func (d *Daemon) pruneCompactedOutputsLocked(newHostCfg map[string]domain.Host, newSvcCfg map[domain.ServiceKey]domain.Service) {
	for name := range d.hostOutputs {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostOutputs, name)
		}
	}
	for name := range d.hostLongOutputs {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostLongOutputs, name)
		}
	}
	for key := range d.svcOutputs {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcOutputs, key)
		}
	}
	for key := range d.svcLongOutputs {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcLongOutputs, key)
		}
	}
	d.outputMetaMu.Lock()
	for name := range d.hostOutMeta {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostOutMeta, name)
		}
	}
	for key := range d.svcOutMeta {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcOutMeta, key)
		}
	}
	d.outputMetaMu.Unlock()
	d.brokMetaMu.Lock()
	for name := range d.hostLastBrokLong {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostLastBrokLong, name)
		}
	}
	for key := range d.svcLastBrokLong {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcLastBrokLong, key)
		}
	}
	d.brokMetaMu.Unlock()
}

func (d *Daemon) forgetHostOutputsLocked(forget map[string]bool) {
	if len(forget) == 0 {
		return
	}
	for name := range forget {
		d.clearHostOutputsLocked(name)
	}
	for key := range d.svcOutputs {
		if forget[key.HostName] {
			delete(d.svcOutputs, key)
		}
	}
	for key := range d.svcLongOutputs {
		if forget[key.HostName] {
			delete(d.svcLongOutputs, key)
		}
	}
	d.outputMetaMu.Lock()
	for key := range d.svcOutMeta {
		if forget[key.HostName] {
			delete(d.svcOutMeta, key)
		}
	}
	d.outputMetaMu.Unlock()
	d.brokMetaMu.Lock()
	for key := range d.svcLastBrokLong {
		if forget[key.HostName] {
			delete(d.svcLastBrokLong, key)
		}
	}
	d.brokMetaMu.Unlock()
}

// hostBrokSnapshot clones a HostStatus sharing immutable slices/maps while copying
// StateHistory (mutated in place by updateFlapState) for safe cross-goroutine marshaling.
func hostBrokSnapshot(h *domain.HostStatus) *domain.HostStatus {
	if h == nil {
		return nil
	}
	cp := *h
	cp.StateHistory = domain.CloneInts(h.StateHistory)
	return &cp
}

func svcBrokSnapshot(s *domain.ServiceStatus) *domain.ServiceStatus {
	if s == nil {
		return nil
	}
	cp := *s
	cp.StateHistory = domain.CloneInts(s.StateHistory)
	return &cp
}

func (d *Daemon) prepareHostBrokLocked(st *domain.HostStatus, ts time.Time) pendingBrok {
	clone := hostBrokSnapshot(st)
	pb := pendingBrok{
		typ:     domain.BrokHostStatus,
		ts:      ts,
		payload: clone,
	}
	name := st.Name
	if oc, ok := d.hostOutputs[name]; ok && clone.Output == "" && !oc.IsEmpty() {
		pb.outputCompact = oc
		pb.outputHasCompact = true
	}
	if d.opts.DisableOutputMutualization {
		return pb
	}

	sl, hasStored := d.hostLongOutputs[name]
	if hasStored && clone.LongOutput == "" && sl.isStored() {
		if sl.sha256 != "" && len(sl.blob) > 0 {
			meta := lastBrokLongMeta{sha256: sl.sha256, dictID: sl.dictID}
			pb.hasCommitLongMeta = true
			pb.commitObjType = domain.ObjectHost
			pb.commitHost = name
			pb.commitLongMeta = meta

			d.brokMetaMu.Lock()
			prev, ok := d.hostLastBrokLong[name]
			d.brokMetaMu.Unlock()
			if ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sl.sha256
				return pb
			}
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sl.sha256
			pb.longOutputDictID = sl.dictID
			pb.longOutputBlob = sl.blob
			pb.commitLongMeta.dictID = sl.dictID
			return pb
		}
		pb.longOutputCompact = sl.compact
		pb.longOutputHasCompact = sl.compact.IsCompacted()
		pb.clearCommitLongMeta = true
		pb.commitObjType = domain.ObjectHost
		pb.commitHost = name
		return pb
	}

	if len(clone.LongOutput) >= outputcodec.MinCompressBytes {
		sha := sl.sha256
		if sha != "" {
			cfg := d.hostCfg[name]
			family := outputcodec.FamilyKeyForRealm(cfg.Realm, string(domain.ObjectHost), cfg.CheckCommand, "")
			var activeDictID int32
			if d.outputCodec != nil {
				activeDictID = d.outputCodec.ActiveDictID(family)
			}
			meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
			plain := clone.LongOutput
			clone.LongOutput = ""
			pb.hasCommitLongMeta = true
			pb.commitObjType = domain.ObjectHost
			pb.commitHost = name
			pb.commitLongMeta = meta

			d.brokMetaMu.Lock()
			prev, ok := d.hostLastBrokLong[name]
			d.brokMetaMu.Unlock()
			if ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sha
				return pb
			}
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sha
			pb.longOutputFamily = family
			pb.longOutputPlain = plain
			return pb
		}
	}
	pb.clearCommitLongMeta = true
	pb.commitObjType = domain.ObjectHost
	pb.commitHost = name
	return pb
}

func (d *Daemon) prepareServiceBrokLocked(st *domain.ServiceStatus, ts time.Time) pendingBrok {
	clone := svcBrokSnapshot(st)
	pb := pendingBrok{
		typ:     domain.BrokServiceStatus,
		ts:      ts,
		payload: clone,
	}
	key := st.Key()
	if oc, ok := d.svcOutputs[key]; ok && clone.Output == "" && !oc.IsEmpty() {
		pb.outputCompact = oc
		pb.outputHasCompact = true
	}
	if d.opts.DisableOutputMutualization {
		return pb
	}

	sl, hasStored := d.svcLongOutputs[key]
	if hasStored && clone.LongOutput == "" && sl.isStored() {
		if sl.sha256 != "" && len(sl.blob) > 0 {
			meta := lastBrokLongMeta{sha256: sl.sha256, dictID: sl.dictID}
			pb.hasCommitLongMeta = true
			pb.commitObjType = domain.ObjectService
			pb.commitHost = key.HostName
			pb.commitSvc = key.Description
			pb.commitLongMeta = meta

			d.brokMetaMu.Lock()
			prev, ok := d.svcLastBrokLong[key]
			d.brokMetaMu.Unlock()
			if ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sl.sha256
				return pb
			}
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sl.sha256
			pb.longOutputDictID = sl.dictID
			pb.longOutputBlob = sl.blob
			pb.commitLongMeta.dictID = sl.dictID
			return pb
		}
		pb.longOutputCompact = sl.compact
		pb.longOutputHasCompact = sl.compact.IsCompacted()
		pb.clearCommitLongMeta = true
		pb.commitObjType = domain.ObjectService
		pb.commitHost = key.HostName
		pb.commitSvc = key.Description
		return pb
	}

	if len(clone.LongOutput) >= outputcodec.MinCompressBytes {
		sha := sl.sha256
		if sha != "" {
			cfg := d.svcCfg[key]
			family := outputcodec.FamilyKeyForRealm(cfg.Realm, string(domain.ObjectService), cfg.CheckCommand, key.Description)
			var activeDictID int32
			if d.outputCodec != nil {
				activeDictID = d.outputCodec.ActiveDictID(family)
			}
			meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
			plain := clone.LongOutput
			clone.LongOutput = ""
			pb.hasCommitLongMeta = true
			pb.commitObjType = domain.ObjectService
			pb.commitHost = key.HostName
			pb.commitSvc = key.Description
			pb.commitLongMeta = meta

			d.brokMetaMu.Lock()
			prev, ok := d.svcLastBrokLong[key]
			d.brokMetaMu.Unlock()
			if ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sha
				return pb
			}
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sha
			pb.longOutputFamily = family
			pb.longOutputPlain = plain
			return pb
		}
	}
	pb.clearCommitLongMeta = true
	pb.commitObjType = domain.ObjectService
	pb.commitHost = key.HostName
	pb.commitSvc = key.Description
	return pb
}

func (d *Daemon) buildInitialSyncSnapshotLocked() *initialSyncJob {
	job := &initialSyncJob{
		payload: domain.InitialSyncPayload{
			SchedulerName:    d.opts.Name,
			Hosts:            make([]domain.HostStatus, 0, len(d.hosts)),
			Services:         make([]domain.ServiceStatus, 0, len(d.svcs)),
			Downtimes:        make([]domain.Downtime, 0, len(d.downtimes)),
			Acknowledgements: make([]domain.Acknowledgement, 0, len(d.acks)),
			Comments:         make([]domain.Comment, 0, len(d.comments)),
			ContactDowntimes: make([]domain.ContactDowntime, 0, len(d.contactDowntimes)),
			Overrides:        d.overrideListLocked(),
		},
	}
	for _, h := range d.hosts {
		cp := *hostBrokSnapshot(h)
		job.payload.Hosts = append(job.payload.Hosts, cp)
		if len(d.hostOutputs) > 0 {
			if job.hostOuts == nil {
				job.hostOuts = make([]outputcodec.CompactText, len(job.payload.Hosts)-1, len(d.hosts))
			}
			job.hostOuts = append(job.hostOuts, d.hostOutputs[h.Name])
		}
		if len(d.hostLongOutputs) > 0 {
			if job.hostLongs == nil {
				job.hostLongs = make([]storedLongOutput, len(job.payload.Hosts)-1, len(d.hosts))
			}
			job.hostLongs = append(job.hostLongs, d.hostLongOutputs[h.Name])
		}
	}
	for _, s := range d.svcs {
		cp := *svcBrokSnapshot(s)
		key := s.Key()
		job.payload.Services = append(job.payload.Services, cp)
		if len(d.svcOutputs) > 0 {
			if job.svcOuts == nil {
				job.svcOuts = make([]outputcodec.CompactText, len(job.payload.Services)-1, len(d.svcs))
			}
			job.svcOuts = append(job.svcOuts, d.svcOutputs[key])
		}
		if len(d.svcLongOutputs) > 0 {
			if job.svcLongs == nil {
				job.svcLongs = make([]storedLongOutput, len(job.payload.Services)-1, len(d.svcs))
			}
			job.svcLongs = append(job.svcLongs, d.svcLongOutputs[key])
		}
	}
	for _, dt := range d.downtimes {
		job.payload.Downtimes = append(job.payload.Downtimes, dt)
	}
	for _, a := range d.acks {
		job.payload.Acknowledgements = append(job.payload.Acknowledgements, a)
	}
	for _, c := range d.comments {
		job.payload.Comments = append(job.payload.Comments, c)
	}
	for _, cd := range d.contactDowntimes {
		job.payload.ContactDowntimes = append(job.payload.ContactDowntimes, cd)
	}
	return job
}

func (d *Daemon) finalizeInitialSyncPayload(job *initialSyncJob) {
	if job == nil {
		return
	}
	var hostSidecars []domain.LongOutputSidecar
	for i := range job.payload.Hosts {
		if i < len(job.hostOuts) && job.payload.Hosts[i].Output == "" && !job.hostOuts[i].IsEmpty() {
			job.payload.Hosts[i].Output = job.hostOuts[i].String()
		}
		if i < len(job.hostLongs) && job.payload.Hosts[i].LongOutput == "" {
			sl := job.hostLongs[i]
			if len(sl.blob) > 0 {
				if hostSidecars == nil {
					hostSidecars = make([]domain.LongOutputSidecar, len(job.payload.Hosts))
				}
				hostSidecars[i] = domain.LongOutputSidecar{
					Mode:   domain.BrokLongOutputZstd,
					DictID: sl.dictID,
					SHA256: sl.sha256,
					Blob:   sl.blob,
				}
			} else if sl.compact.IsCompacted() {
				job.payload.Hosts[i].LongOutput = sl.compact.String()
			}
		}
	}
	job.payload.HostLongSidecars = hostSidecars

	var svcSidecars []domain.LongOutputSidecar
	for i := range job.payload.Services {
		if i < len(job.svcOuts) && job.payload.Services[i].Output == "" && !job.svcOuts[i].IsEmpty() {
			job.payload.Services[i].Output = job.svcOuts[i].String()
		}
		if i < len(job.svcLongs) && job.payload.Services[i].LongOutput == "" {
			sl := job.svcLongs[i]
			if len(sl.blob) > 0 {
				if svcSidecars == nil {
					svcSidecars = make([]domain.LongOutputSidecar, len(job.payload.Services))
				}
				svcSidecars[i] = domain.LongOutputSidecar{
					Mode:   domain.BrokLongOutputZstd,
					DictID: sl.dictID,
					SHA256: sl.sha256,
					Blob:   sl.blob,
				}
			} else if sl.compact.IsCompacted() {
				job.payload.Services[i].LongOutput = sl.compact.String()
			}
		}
	}
	job.payload.ServiceLongSidecars = svcSidecars
}

func (d *Daemon) marshalPendingBrok(item pendingBrok) (domain.Brok, lastBrokLongMeta, bool, error) {
	brok := domain.Brok{
		Type:      item.typ,
		Timestamp: item.ts,
		Source:    d.opts.Name,
	}
	if item.initSync != nil {
		d.finalizeInitialSyncPayload(item.initSync)
		raw, err := json.Marshal(item.initSync.payload)
		if err != nil {
			return brok, lastBrokLongMeta{}, false, err
		}
		brok.Payload = raw
		return brok, lastBrokLongMeta{}, false, nil
	}

	var hSt *domain.HostStatus
	var sSt *domain.ServiceStatus
	switch st := item.payload.(type) {
	case *domain.HostStatus:
		hSt = st
	case *domain.ServiceStatus:
		sSt = st
	}
	setOut := func(v string) {
		if hSt != nil {
			hSt.Output = v
		} else if sSt != nil {
			sSt.Output = v
		}
	}
	setLong := func(v string) {
		if hSt != nil {
			hSt.LongOutput = v
		} else if sSt != nil {
			sSt.LongOutput = v
		}
	}

	if item.outputHasCompact {
		setOut(item.outputCompact.String())
	}

	commitMeta := item.commitLongMeta
	hasMeta := item.hasCommitLongMeta

	switch item.longOutputMode {
	case domain.BrokLongOutputUnchanged:
		setLong("")
		brok.LongOutputMode = domain.BrokLongOutputUnchanged
		brok.LongOutputSHA256 = item.longOutputSHA256
	case domain.BrokLongOutputZstd:
		if len(item.longOutputBlob) > 0 {
			setLong("")
			brok.LongOutputMode = domain.BrokLongOutputZstd
			brok.LongOutputDictID = item.longOutputDictID
			brok.LongOutputSHA256 = item.longOutputSHA256
			brok.LongOutputBlob = item.longOutputBlob
			commitMeta.dictID = item.longOutputDictID
			break
		}
		plain := item.longOutputPlain
		if item.longOutputHasCompact {
			plain = item.longOutputCompact.String()
		}
		if d.outputCodec != nil {
			if dictID, blob, ok := d.outputCodec.Encode(item.longOutputFamily, plain); ok {
				setLong("")
				brok.LongOutputMode = domain.BrokLongOutputZstd
				brok.LongOutputDictID = dictID
				brok.LongOutputSHA256 = item.longOutputSHA256
				brok.LongOutputBlob = blob
				commitMeta.dictID = dictID
				break
			}
		}
		// Incompressible fallback: embed plaintext inline and clear sidecar metadata.
		setLong(plain)
		commitMeta.dictID = -1
	default:
		if item.longOutputHasCompact {
			setLong(item.longOutputCompact.String())
		}
	}

	raw, err := marshalBrokJSON(item.payload)
	if err != nil {
		return brok, lastBrokLongMeta{}, false, err
	}
	brok.Payload = raw
	return brok, commitMeta, hasMeta, nil
}

var brokJSONBufPool = sync.Pool{
	New: func() any {
		b := &bytes.Buffer{}
		b.Grow(1024)
		return b
	},
}

func marshalBrokJSON(v any) (json.RawMessage, error) {
	buf := brokJSONBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if buf.Cap() <= 256<<10 {
			brokJSONBufPool.Put(buf)
		}
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	out := bytes.Clone(b)
	if buf.Cap() <= 256<<10 {
		brokJSONBufPool.Put(buf)
	}
	return out, nil
}

// materializeInitialSyncPayloadForLegacyBroker expands Zstd sidecars inline on p for Brokers
// that do not advertise CapabilityOutputSidecar, avoiding an extra JSON marshal/unmarshal pass.
func (d *Daemon) materializeInitialSyncPayloadForLegacyBroker(ctx context.Context, p *domain.InitialSyncPayload) {
	if p == nil {
		return
	}
	if len(p.HostLongSidecars) == len(p.Hosts) {
		for idx, sc := range p.HostLongSidecars {
			if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && d.outputCodec != nil {
				if dec, err := d.outputCodec.Decode(ctx, sc.DictID, sc.Blob); err == nil {
					p.Hosts[idx].LongOutput = dec
				}
			}
		}
		p.HostLongSidecars = nil
	}
	if len(p.ServiceLongSidecars) == len(p.Services) {
		for idx, sc := range p.ServiceLongSidecars {
			if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && d.outputCodec != nil {
				if dec, err := d.outputCodec.Decode(ctx, sc.DictID, sc.Blob); err == nil {
					p.Services[idx].LongOutput = dec
				}
			}
		}
		p.ServiceLongSidecars = nil
	}
}

// materializeBrokBatchForLegacyBroker converts sidecar/unchanged broks into inline Payload.long_output
// for Brokers that do not advertise CapabilityOutputSidecar during rolling upgrades.
func (d *Daemon) materializeBrokBatchForLegacyBroker(ctx context.Context, resp rpc.BrokBatchResponse) rpc.BrokBatchResponse {
	if len(resp.Broks) == 0 {
		return resp
	}
	baseCtx := ctx
	out := make([]domain.Brok, len(resp.Broks))
	copy(out, resp.Broks)
	for i := range out {
		b := &out[i]
		if b.Type == domain.BrokInitialSync {
			var p domain.InitialSyncPayload
			if err := json.Unmarshal(b.Payload, &p); err != nil {
				continue
			}
			changed := false
			if len(p.HostLongSidecars) == len(p.Hosts) {
				for idx, sc := range p.HostLongSidecars {
					if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && d.outputCodec != nil {
						if dec, err := d.outputCodec.Decode(baseCtx, sc.DictID, sc.Blob); err == nil {
							p.Hosts[idx].LongOutput = dec
						}
					}
				}
				p.HostLongSidecars = nil
				changed = true
			}
			if len(p.ServiceLongSidecars) == len(p.Services) {
				for idx, sc := range p.ServiceLongSidecars {
					if sc.Mode == domain.BrokLongOutputZstd && len(sc.Blob) > 0 && d.outputCodec != nil {
						if dec, err := d.outputCodec.Decode(baseCtx, sc.DictID, sc.Blob); err == nil {
							p.Services[idx].LongOutput = dec
						}
					}
				}
				p.ServiceLongSidecars = nil
				changed = true
			}
			if changed {
				if raw, err := json.Marshal(p); err == nil {
					b.Payload = raw
				}
			}
			continue
		}
		if b.LongOutputMode == "" {
			continue
		}
		var plain string
		var ok bool
		if b.LongOutputMode == domain.BrokLongOutputZstd && len(b.LongOutputBlob) > 0 && d.outputCodec != nil {
			if dec, err := d.outputCodec.Decode(baseCtx, b.LongOutputDictID, b.LongOutputBlob); err == nil {
				plain = dec
				ok = true
			}
		} else if b.LongOutputMode == domain.BrokLongOutputUnchanged && b.LongOutputSHA256 != "" {
			plain, ok = d.lookupLongOutputBySHA(b)
		}
		if ok {
			b.Payload = patchPayloadLongOutput(b.Type, b.Payload, plain)
		}
		b.LongOutputMode = ""
		b.LongOutputDictID = 0
		b.LongOutputSHA256 = ""
		b.LongOutputBlob = nil
	}
	resp.Broks = out
	return resp
}

func (d *Daemon) lookupLongOutputBySHA(b *domain.Brok) (string, bool) {
	switch b.Type {
	case domain.BrokHostStatus:
		var h domain.HostStatus
		if err := json.Unmarshal(b.Payload, &h); err != nil {
			return "", false
		}
		d.mu.Lock()
		sl, ok := d.hostLongOutputs[h.Name]
		inline := ""
		if st := d.hosts[h.Name]; st != nil {
			inline = st.LongOutput
		}
		d.mu.Unlock()
		if ok && sl.sha256 == b.LongOutputSHA256 {
			if sl.isStored() {
				return d.decodeStoredLong(sl), true
			}
			return inline, true
		}
	case domain.BrokServiceStatus:
		var s domain.ServiceStatus
		if err := json.Unmarshal(b.Payload, &s); err != nil {
			return "", false
		}
		k := s.Key()
		d.mu.Lock()
		sl, ok := d.svcLongOutputs[k]
		inline := ""
		if st := d.svcs[k]; st != nil {
			inline = st.LongOutput
		}
		d.mu.Unlock()
		if ok && sl.sha256 == b.LongOutputSHA256 {
			if sl.isStored() {
				return d.decodeStoredLong(sl), true
			}
			return inline, true
		}
	default:
	}
	return "", false
}

func patchPayloadLongOutput(typ domain.BrokType, raw json.RawMessage, longOut string) json.RawMessage {
	switch typ {
	case domain.BrokHostStatus:
		var h domain.HostStatus
		if err := json.Unmarshal(raw, &h); err != nil {
			return raw
		}
		h.LongOutput = longOut
		if out, err := json.Marshal(h); err == nil {
			return out
		}
	case domain.BrokServiceStatus:
		var s domain.ServiceStatus
		if err := json.Unmarshal(raw, &s); err != nil {
			return raw
		}
		s.LongOutput = longOut
		if out, err := json.Marshal(s); err == nil {
			return out
		}
	default:
	}
	return raw
}

// CompactedOutputPrivateBytes returns the estimated unshared memory used by compacted/compressed
// and inline Host/Service Output and LongOutput strings held by this Scheduler.
func (d *Daemon) CompactedOutputPrivateBytes() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	total := 0
	for _, h := range d.hosts {
		total += len(h.Output) + len(h.LongOutput)
	}
	for _, c := range d.hostOutputs {
		total += c.PrivateBytes()
	}
	for _, sl := range d.hostLongOutputs {
		total += sl.privateBytes()
	}
	for _, s := range d.svcs {
		total += len(s.Output) + len(s.LongOutput)
	}
	for _, c := range d.svcOutputs {
		total += c.PrivateBytes()
	}
	for _, sl := range d.svcLongOutputs {
		total += sl.privateBytes()
	}
	return total
}

func (d *Daemon) triggerDictSync() {
	if !d.ownsCodec || d.dictSyncCh == nil {
		return
	}
	select {
	case d.dictSyncCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) runDictSyncLoop(ctx context.Context) {
	ticker := time.NewTicker(dictSyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.dictSyncCh:
			if d.ownsCodec {
				d.syncOutputDictionaries(ctx)
			}
		case <-ticker.C:
			if d.ownsCodec {
				d.syncOutputDictionaries(ctx)
			}
		}
	}
}

func (d *Daemon) fetchOutputDictLazy(ctx context.Context, dictID int32) (*outputcodec.Dictionary, error) {
	if d.client == nil || d.opts.DisableOutputMutualization {
		return nil, zstd.ErrUnknownDictionary
	}
	urls := d.getBrokerURLs()
	if len(urls) == 0 {
		return nil, zstd.ErrUnknownDictionary
	}
	var lastErr error
	for _, u := range urls {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fetchCtx, cancel := context.WithTimeout(ctx, dictFetchByIDTimeout)
		dict, err := d.client.FetchOutputDictionaryByID(fetchCtx, u, d.opts.Realm, dictID)
		cancel()
		if err == nil {
			cp := dict
			return &cp, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, zstd.ErrUnknownDictionary
}

func (d *Daemon) prefetchRetentionDicts(ctx context.Context, brokerURLs []string, hydrated *domain.RetentionSnapshot) {
	if hydrated == nil || d.outputCodec == nil || d.client == nil || d.opts.DisableOutputMutualization || len(brokerURLs) == 0 {
		return
	}
	var missing map[int32]struct{}
	addMissing := func(sidecars []domain.LongOutputSidecar) {
		for _, sc := range sidecars {
			if sc.Mode == domain.BrokLongOutputZstd && sc.DictID > 0 && len(sc.Blob) > 0 && !d.outputCodec.HasDict(sc.DictID) {
				if missing == nil {
					missing = make(map[int32]struct{})
				}
				missing[sc.DictID] = struct{}{}
			}
		}
	}
	addMissing(hydrated.HostLongSidecars)
	addMissing(hydrated.ServiceLongSidecars)
	for dictID := range missing {
		if ctx.Err() != nil {
			return
		}
		for _, u := range brokerURLs {
			fetchCtx, cancel := context.WithTimeout(ctx, dictFetchByIDTimeout)
			dict, err := d.client.FetchOutputDictionaryByID(fetchCtx, u, d.opts.Realm, dictID)
			cancel()
			if err == nil {
				if rerr := d.outputCodec.RegisterForDecode(dict); rerr != nil {
					d.logger.Warn("failed to cache prefetched output dictionary", "dict_id", dictID, "err", rerr)
				}
				break
			}
		}
	}
}

func (d *Daemon) collectPinnedDictIDsLocked() map[int32]struct{} {
	var pinned map[int32]struct{}
	for _, sl := range d.hostLongOutputs {
		if sl.dictID > 0 && len(sl.blob) > 0 {
			if pinned == nil {
				pinned = make(map[int32]struct{})
			}
			pinned[sl.dictID] = struct{}{}
		}
	}
	for _, sl := range d.svcLongOutputs {
		if sl.dictID > 0 && len(sl.blob) > 0 {
			if pinned == nil {
				pinned = make(map[int32]struct{})
			}
			pinned[sl.dictID] = struct{}{}
		}
	}
	return pinned
}

// syncOutputDictionaries performs an incremental ETag-conditional sync of active, realm-scoped
// shared Zstd dictionaries from configured Brokers.
func (d *Daemon) syncOutputDictionaries(ctx context.Context) {
	if d.outputCodec == nil || d.client == nil || d.opts.DisableOutputMutualization {
		return
	}
	d.mu.Lock()
	urls := append([]string(nil), d.brokerURLs...)
	etag := d.lastDictETag
	d.mu.Unlock()
	if len(urls) == 0 {
		return
	}
	now := d.clk.Now()
	for _, u := range urls {
		if ctx.Err() != nil {
			return
		}
		fetchCtx, cancel := context.WithTimeout(ctx, dictSyncTimeout)
		resp, newETag, notMod, err := d.client.FetchOutputDictionariesWithOptions(fetchCtx, u, d.opts.Realm, true, etag)
		cancel()
		if err != nil {
			d.mu.Lock()
			if d.dictSyncWarnAt == nil {
				d.dictSyncWarnAt = make(map[string]time.Time)
			}
			lastWarn := d.dictSyncWarnAt[u]
			shouldWarn := lastWarn.IsZero() || now.Sub(lastWarn) >= dictSyncWarnInterval
			if shouldWarn {
				d.dictSyncWarnAt[u] = now
			}
			d.mu.Unlock()
			if shouldWarn {
				d.logger.Warn("output dictionary sync failed for broker", "broker_url", u, "err", err)
			}
			continue
		}
		if notMod {
			return
		}
		d.mu.Lock()
		pinnedIDs := d.collectPinnedDictIDsLocked()
		d.mu.Unlock()
		d.outputCodec.ReconcileDictionaries(resp.Dictionaries, pinnedIDs)
		if newETag != "" {
			d.mu.Lock()
			d.lastDictETag = newETag
			d.mu.Unlock()
		}
		return
	}
}
