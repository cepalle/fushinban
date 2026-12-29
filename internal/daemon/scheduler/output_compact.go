// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/outputcodec"
)

const (
	dictSyncInterval = 30 * time.Second
	dictSyncTimeout  = 5 * time.Second
)

type lastBrokLongMeta struct {
	sha256 string
	dictID int32
}

type precomputedResult struct {
	outRaw      string
	longRaw     string
	outCompact  outputcodec.CompactText
	longCompact outputcodec.CompactText
	longSHA     string
}

type initialSyncJob struct {
	payload   domain.InitialSyncPayload
	hostOuts  []outputcodec.CompactText
	hostLongs []outputcodec.CompactText
	svcOuts   []outputcodec.CompactText
	svcLongs  []outputcodec.CompactText
}

func precomputeOutputs(hostHint, output, longOutput string) precomputedResult {
	pre := precomputedResult{
		outRaw:  output,
		longRaw: longOutput,
	}
	if len(output) >= outputcodec.MinCompactOutputBytes {
		pre.outCompact = outputcodec.CompactWithMin(output, hostHint, outputcodec.MinCompactOutputBytes)
	}
	if len(longOutput) >= outputcodec.MinCompactBytes {
		pre.longCompact = outputcodec.Compact(longOutput, hostHint)
	}
	if len(longOutput) >= outputcodec.MinCompressBytes {
		pre.longSHA = outputcodec.SHA256Hex(longOutput)
	}
	return pre
}

func precomputeCheckResults(results []domain.CheckResult) []precomputedResult {
	if len(results) == 0 {
		return nil
	}
	out := make([]precomputedResult, len(results))
	for i := range results {
		out[i] = precomputeOutputs(results[i].HostName, results[i].Output, results[i].LongOutput)
	}
	return out
}

func precomputeRetentionOutputs(
	hydrated *domain.RetentionSnapshot,
	taken *takeover,
) (retHost map[string]precomputedResult, retSvc map[domain.ServiceKey]precomputedResult, takenHost map[string]precomputedResult, takenSvc map[domain.ServiceKey]precomputedResult) {
	if hydrated != nil {
		if len(hydrated.Hosts) > 0 {
			retHost = make(map[string]precomputedResult, len(hydrated.Hosts))
			for i := range hydrated.Hosts {
				h := &hydrated.Hosts[i]
				retHost[h.Name] = precomputeOutputs(h.Name, h.Output, h.LongOutput)
			}
		}
		if len(hydrated.Services) > 0 {
			retSvc = make(map[domain.ServiceKey]precomputedResult, len(hydrated.Services))
			for i := range hydrated.Services {
				s := &hydrated.Services[i]
				retSvc[s.Key()] = precomputeOutputs(s.HostName, s.Output, s.LongOutput)
			}
		}
	}
	if taken != nil {
		if len(taken.hosts) > 0 {
			takenHost = make(map[string]precomputedResult, len(taken.hosts))
			for name, h := range taken.hosts {
				if h != nil {
					takenHost[name] = precomputeOutputs(name, h.Output, h.LongOutput)
				}
			}
		}
		if len(taken.services) > 0 {
			takenSvc = make(map[domain.ServiceKey]precomputedResult, len(taken.services))
			for k, s := range taken.services {
				if s != nil {
					takenSvc[k] = precomputeOutputs(s.HostName, s.Output, s.LongOutput)
				}
			}
		}
	}
	return retHost, retSvc, takenHost, takenSvc
}

func (d *Daemon) clearHostOutputsLocked(name string) {
	delete(d.hostOutputs, name)
	delete(d.hostLongOutputs, name)
	delete(d.hostLongHashes, name)
	delete(d.hostLastBrokLong, name)
}

func (d *Daemon) clearSvcOutputsLocked(key domain.ServiceKey) {
	delete(d.svcOutputs, key)
	delete(d.svcLongOutputs, key)
	delete(d.svcLongHashes, key)
	delete(d.svcLastBrokLong, key)
}

func (d *Daemon) clearCompactedOutputsLocked() {
	d.hostOutputs = make(map[string]outputcodec.CompactText)
	d.hostLongOutputs = make(map[string]outputcodec.CompactText)
	d.hostLongHashes = make(map[string]string)
	d.svcOutputs = make(map[domain.ServiceKey]outputcodec.CompactText)
	d.svcLongOutputs = make(map[domain.ServiceKey]outputcodec.CompactText)
	d.svcLongHashes = make(map[domain.ServiceKey]string)
}

func (d *Daemon) clearLastBrokLongLocked() {
	d.hostLastBrokLong = make(map[string]lastBrokLongMeta)
	d.svcLastBrokLong = make(map[domain.ServiceKey]lastBrokLongMeta)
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
		delete(d.hostLongOutputs, name)
		delete(d.hostLongHashes, name)
		if len(st.LongOutput) < outputcodec.MinCompressBytes {
			delete(d.hostLastBrokLong, name)
		}
		return
	}
	if pre.longCompact.IsCompacted() {
		d.hostLongOutputs[name] = pre.longCompact
		st.LongOutput = ""
	} else {
		delete(d.hostLongOutputs, name)
	}
	if pre.longSHA != "" {
		d.hostLongHashes[name] = pre.longSHA
	} else {
		delete(d.hostLongHashes, name)
		delete(d.hostLastBrokLong, name)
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
		delete(d.svcLongOutputs, key)
		delete(d.svcLongHashes, key)
		if len(st.LongOutput) < outputcodec.MinCompressBytes {
			delete(d.svcLastBrokLong, key)
		}
		return
	}
	if pre.longCompact.IsCompacted() {
		d.svcLongOutputs[key] = pre.longCompact
		st.LongOutput = ""
	} else {
		delete(d.svcLongOutputs, key)
	}
	if pre.longSHA != "" {
		d.svcLongHashes[key] = pre.longSHA
	} else {
		delete(d.svcLongHashes, key)
		delete(d.svcLastBrokLong, key)
	}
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

func (d *Daemon) hostLongOutputLocked(name string, st *domain.HostStatus) string {
	if st == nil {
		return ""
	}
	if st.LongOutput != "" {
		return st.LongOutput
	}
	if c, ok := d.hostLongOutputs[name]; ok && !c.IsEmpty() {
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

func (d *Daemon) svcLongOutputLocked(key domain.ServiceKey, st *domain.ServiceStatus) string {
	if st == nil {
		return ""
	}
	if st.LongOutput != "" {
		return st.LongOutput
	}
	if c, ok := d.svcLongOutputs[key]; ok && !c.IsEmpty() {
		return c.String()
	}
	return ""
}

func (d *Daemon) materializedHostCopyLocked(st *domain.HostStatus) *domain.HostStatus {
	if st == nil {
		return nil
	}
	oc, hasOut := d.hostOutputs[st.Name]
	lc, hasLong := d.hostLongOutputs[st.Name]
	needOut := hasOut && st.Output == "" && !oc.IsEmpty()
	needLong := hasLong && st.LongOutput == "" && !lc.IsEmpty()
	if !needOut && !needLong {
		return st
	}
	cp := *st
	if needOut {
		cp.Output = oc.String()
	}
	if needLong {
		cp.LongOutput = lc.String()
	}
	return &cp
}

func (d *Daemon) materializedSvcCopyLocked(st *domain.ServiceStatus) *domain.ServiceStatus {
	if st == nil {
		return nil
	}
	key := st.Key()
	oc, hasOut := d.svcOutputs[key]
	lc, hasLong := d.svcLongOutputs[key]
	needOut := hasOut && st.Output == "" && !oc.IsEmpty()
	needLong := hasLong && st.LongOutput == "" && !lc.IsEmpty()
	if !needOut && !needLong {
		return st
	}
	cp := *st
	if needOut {
		cp.Output = oc.String()
	}
	if needLong {
		cp.LongOutput = lc.String()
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
	for name := range d.hostLongHashes {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostLongHashes, name)
		}
	}
	for name := range d.hostLastBrokLong {
		if _, ok := newHostCfg[name]; !ok {
			delete(d.hostLastBrokLong, name)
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
	for key := range d.svcLongHashes {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcLongHashes, key)
		}
	}
	for key := range d.svcLastBrokLong {
		if _, ok := newSvcCfg[key]; !ok {
			delete(d.svcLastBrokLong, key)
		}
	}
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
	for key := range d.svcLongHashes {
		if forget[key.HostName] {
			delete(d.svcLongHashes, key)
		}
	}
	for key := range d.svcLastBrokLong {
		if forget[key.HostName] {
			delete(d.svcLastBrokLong, key)
		}
	}
}

func (d *Daemon) prepareHostBrokLocked(st *domain.HostStatus, ts time.Time) pendingBrok {
	clone := st.Clone()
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

	lc, hasCompact := d.hostLongOutputs[name]
	if hasCompact && clone.LongOutput == "" && !lc.IsEmpty() {
		if lc.Len() >= outputcodec.MinCompressBytes {
			sha := d.hostLongHashes[name]
			if sha != "" {
				var checkCmd string
				if cfg, ok := d.hostCfg[name]; ok {
					checkCmd = cfg.CheckCommand
				}
				family := outputcodec.FamilyKey("host", checkCmd, "")
				var activeDictID int32
				if d.outputCodec != nil {
					activeDictID = d.outputCodec.ActiveDictID(family)
				}
				meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
				if prev, ok := d.hostLastBrokLong[name]; ok && prev == meta {
					pb.longOutputMode = domain.BrokLongOutputUnchanged
					pb.longOutputSHA256 = sha
					return pb
				}
				d.hostLastBrokLong[name] = meta
				pb.longOutputMode = domain.BrokLongOutputZstd
				pb.longOutputSHA256 = sha
				pb.longOutputFamily = family
				pb.longOutputCompact = lc
				pb.longOutputHasCompact = true
				return pb
			}
		}
		pb.longOutputCompact = lc
		pb.longOutputHasCompact = true
		delete(d.hostLastBrokLong, name)
		return pb
	}

	if len(clone.LongOutput) >= outputcodec.MinCompressBytes {
		sha := d.hostLongHashes[name]
		if sha != "" {
			var checkCmd string
			if cfg, ok := d.hostCfg[name]; ok {
				checkCmd = cfg.CheckCommand
			}
			family := outputcodec.FamilyKey("host", checkCmd, "")
			var activeDictID int32
			if d.outputCodec != nil {
				activeDictID = d.outputCodec.ActiveDictID(family)
			}
			meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
			plain := clone.LongOutput
			clone.LongOutput = ""
			if prev, ok := d.hostLastBrokLong[name]; ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sha
				return pb
			}
			d.hostLastBrokLong[name] = meta
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sha
			pb.longOutputFamily = family
			pb.longOutputPlain = plain
			return pb
		}
	}
	delete(d.hostLastBrokLong, name)
	return pb
}

func (d *Daemon) prepareServiceBrokLocked(st *domain.ServiceStatus, ts time.Time) pendingBrok {
	clone := st.Clone()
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

	lc, hasCompact := d.svcLongOutputs[key]
	if hasCompact && clone.LongOutput == "" && !lc.IsEmpty() {
		if lc.Len() >= outputcodec.MinCompressBytes {
			sha := d.svcLongHashes[key]
			if sha != "" {
				var checkCmd string
				if cfg, ok := d.svcCfg[key]; ok {
					checkCmd = cfg.CheckCommand
				}
				family := outputcodec.FamilyKey("service", checkCmd, key.Description)
				var activeDictID int32
				if d.outputCodec != nil {
					activeDictID = d.outputCodec.ActiveDictID(family)
				}
				meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
				if prev, ok := d.svcLastBrokLong[key]; ok && prev == meta {
					pb.longOutputMode = domain.BrokLongOutputUnchanged
					pb.longOutputSHA256 = sha
					return pb
				}
				d.svcLastBrokLong[key] = meta
				pb.longOutputMode = domain.BrokLongOutputZstd
				pb.longOutputSHA256 = sha
				pb.longOutputFamily = family
				pb.longOutputCompact = lc
				pb.longOutputHasCompact = true
				return pb
			}
		}
		pb.longOutputCompact = lc
		pb.longOutputHasCompact = true
		delete(d.svcLastBrokLong, key)
		return pb
	}

	if len(clone.LongOutput) >= outputcodec.MinCompressBytes {
		sha := d.svcLongHashes[key]
		if sha != "" {
			var checkCmd string
			if cfg, ok := d.svcCfg[key]; ok {
				checkCmd = cfg.CheckCommand
			}
			family := outputcodec.FamilyKey("service", checkCmd, key.Description)
			var activeDictID int32
			if d.outputCodec != nil {
				activeDictID = d.outputCodec.ActiveDictID(family)
			}
			meta := lastBrokLongMeta{sha256: sha, dictID: activeDictID}
			plain := clone.LongOutput
			clone.LongOutput = ""
			if prev, ok := d.svcLastBrokLong[key]; ok && prev == meta {
				pb.longOutputMode = domain.BrokLongOutputUnchanged
				pb.longOutputSHA256 = sha
				return pb
			}
			d.svcLastBrokLong[key] = meta
			pb.longOutputMode = domain.BrokLongOutputZstd
			pb.longOutputSHA256 = sha
			pb.longOutputFamily = family
			pb.longOutputPlain = plain
			return pb
		}
	}
	delete(d.svcLastBrokLong, key)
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
		},
	}
	for _, h := range d.hosts {
		cp := *h.Clone()
		job.payload.Hosts = append(job.payload.Hosts, cp)
		if len(d.hostOutputs) > 0 {
			if job.hostOuts == nil {
				job.hostOuts = make([]outputcodec.CompactText, len(job.payload.Hosts)-1, len(d.hosts))
			}
			job.hostOuts = append(job.hostOuts, d.hostOutputs[h.Name])
		}
		if len(d.hostLongOutputs) > 0 {
			if job.hostLongs == nil {
				job.hostLongs = make([]outputcodec.CompactText, len(job.payload.Hosts)-1, len(d.hosts))
			}
			job.hostLongs = append(job.hostLongs, d.hostLongOutputs[h.Name])
		}
	}
	for _, s := range d.svcs {
		cp := *s.Clone()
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
				job.svcLongs = make([]outputcodec.CompactText, len(job.payload.Services)-1, len(d.svcs))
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

func materializeInitialSync(job *initialSyncJob) {
	if job == nil {
		return
	}
	for i := range job.payload.Hosts {
		if i < len(job.hostOuts) && job.payload.Hosts[i].Output == "" && !job.hostOuts[i].IsEmpty() {
			job.payload.Hosts[i].Output = job.hostOuts[i].String()
		}
		if i < len(job.hostLongs) && job.payload.Hosts[i].LongOutput == "" && !job.hostLongs[i].IsEmpty() {
			job.payload.Hosts[i].LongOutput = job.hostLongs[i].String()
		}
	}
	for i := range job.payload.Services {
		if i < len(job.svcOuts) && job.payload.Services[i].Output == "" && !job.svcOuts[i].IsEmpty() {
			job.payload.Services[i].Output = job.svcOuts[i].String()
		}
		if i < len(job.svcLongs) && job.payload.Services[i].LongOutput == "" && !job.svcLongs[i].IsEmpty() {
			job.payload.Services[i].LongOutput = job.svcLongs[i].String()
		}
	}
}

func (d *Daemon) marshalPendingBrok(item pendingBrok) (domain.Brok, error) {
	brok := domain.Brok{
		Type:      item.typ,
		Timestamp: item.ts,
		Source:    d.opts.Name,
	}
	if item.initSync != nil {
		materializeInitialSync(item.initSync)
		raw, err := json.Marshal(item.initSync.payload)
		if err != nil {
			return brok, err
		}
		brok.Payload = raw
		return brok, nil
	}

	var setOut, setLong func(string)
	switch st := item.payload.(type) {
	case *domain.HostStatus:
		setOut = func(v string) { st.Output = v }
		setLong = func(v string) { st.LongOutput = v }
	case *domain.ServiceStatus:
		setOut = func(v string) { st.Output = v }
		setLong = func(v string) { st.LongOutput = v }
	}

	if setOut != nil && item.outputHasCompact {
		setOut(item.outputCompact.String())
	}

	switch item.longOutputMode {
	case domain.BrokLongOutputUnchanged:
		if setLong != nil {
			setLong("")
		}
		brok.LongOutputMode = domain.BrokLongOutputUnchanged
		brok.LongOutputSHA256 = item.longOutputSHA256
	case domain.BrokLongOutputZstd:
		plain := item.longOutputPlain
		if item.longOutputHasCompact {
			plain = item.longOutputCompact.String()
		}
		if d.outputCodec != nil {
			if dictID, blob, ok := d.outputCodec.Encode(item.longOutputFamily, plain); ok {
				if setLong != nil {
					setLong("")
				}
				brok.LongOutputMode = domain.BrokLongOutputZstd
				brok.LongOutputDictID = dictID
				brok.LongOutputSHA256 = item.longOutputSHA256
				brok.LongOutputBlob = blob
				break
			}
		}
		// Incompressible fallback: embed plaintext inline and clear sidecar metadata.
		if setLong != nil {
			setLong(plain)
		}
	default:
		if setLong != nil && item.longOutputHasCompact {
			setLong(item.longOutputCompact.String())
		}
	}

	raw, err := json.Marshal(item.payload)
	if err != nil {
		return brok, err
	}
	brok.Payload = raw
	return brok, nil
}

// CompactedOutputPrivateBytes returns the estimated unshared memory used by compacted and inline
// Host/Service Output and LongOutput strings held by this Scheduler.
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
	for _, c := range d.hostLongOutputs {
		total += c.PrivateBytes()
	}
	for _, s := range d.svcs {
		total += len(s.Output) + len(s.LongOutput)
	}
	for _, c := range d.svcOutputs {
		total += c.PrivateBytes()
	}
	for _, c := range d.svcLongOutputs {
		total += c.PrivateBytes()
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

// syncOutputDictionaries performs a best-effort fetch of shared Zstd dictionaries from configured Brokers.
func (d *Daemon) syncOutputDictionaries(ctx context.Context) {
	if d.outputCodec == nil || d.client == nil {
		return
	}
	d.mu.Lock()
	urls := append([]string(nil), d.brokerURLs...)
	d.mu.Unlock()
	if len(urls) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for _, u := range urls {
		if ctx.Err() != nil {
			return
		}
		fetchCtx, cancel := context.WithTimeout(ctx, dictSyncTimeout)
		resp, err := d.client.FetchOutputDictionaries(fetchCtx, u)
		cancel()
		if err != nil {
			d.logger.Debug("output dictionary sync failed for broker", "broker_url", u, "err", err)
			continue
		}
		d.outputCodec.LoadDictionaries(resp.Dictionaries)
		return
	}
}
