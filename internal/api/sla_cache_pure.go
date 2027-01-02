// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/sla"
)

const (
	slaComplianceBucketSecs      = 15
	slaComplianceCacheTTL        = 15 * time.Second
	slaComplianceCacheMaxEntries = 64
)

type slaComplianceCacheKeyInput struct {
	cfgHash           string
	unrestricted      bool
	contact           string
	host              string
	service           string
	hasExplicitFromTo bool
	windowParam       string
	period            sla.Period
	explicitRange     bool
	includeSoft       bool
	warningMargin     float64
	now               time.Time
}

// buildSLAComplianceCacheKeys builds the short-TTL memo key (config-hash and
// scope keyed, stable across relative dashboard refreshes) and the singleflight
// key (bucketed to 15-second boundaries via now.Unix()/15).
func buildSLAComplianceCacheKeys(in slaComplianceCacheKeyInput) (memoKey, sfKey string) {
	var rangeKey string
	switch {
	case in.hasExplicitFromTo:
		rangeKey = "range:" + strconv.FormatInt(in.period.From.UTC().Unix(), 10) + ":" + strconv.FormatInt(in.period.To.UTC().Unix(), 10)
	case in.windowParam != "":
		rangeKey = "window:" + strings.ToLower(strings.TrimSpace(in.windowParam))
	default:
		rangeKey = "default"
	}
	memoKey = strings.Join([]string{
		in.cfgHash,
		strconv.FormatBool(in.unrestricted),
		in.contact,
		in.host,
		in.service,
		rangeKey,
		strconv.FormatBool(in.explicitRange),
		strconv.FormatBool(in.includeSoft),
		strconv.FormatFloat(in.warningMargin, 'g', -1, 64),
	}, "\x00")
	bucket := in.now.UTC().Unix() / slaComplianceBucketSecs
	sfKey = memoKey + "\x00" + strconv.FormatInt(bucket, 10)
	return memoKey, sfKey
}

type slaComplianceCacheEntry struct {
	result    sla.ComplianceResult
	cfgHash   string
	createdAt time.Time
	expiresAt time.Time
}

// slaComplianceMemoCore is the pure, lock-free state core for Server's bounded
// short-TTL SLA compliance cache (15s TTL, max 64 entries, config-hash keyed).
type slaComplianceMemoCore struct {
	lastCfgHash string
	entries     map[string]slaComplianceCacheEntry
}

func (c *slaComplianceMemoCore) get(key, cfgHash string, now time.Time) (sla.ComplianceResult, bool) {
	if len(c.entries) == 0 {
		return sla.ComplianceResult{}, false
	}
	if cfgHash != "" && c.lastCfgHash != "" && c.lastCfgHash != cfgHash {
		return sla.ComplianceResult{}, false
	}
	e, ok := c.entries[key]
	if !ok {
		return sla.ComplianceResult{}, false
	}
	nowUTC := now.UTC()
	if e.cfgHash != cfgHash || nowUTC.Before(e.createdAt) || !nowUTC.Before(e.expiresAt) {
		return sla.ComplianceResult{}, false
	}
	return e.result, true
}

func (c *slaComplianceMemoCore) put(key, cfgHash string, res sla.ComplianceResult, now time.Time) {
	nowUTC := now.UTC()
	if c.entries == nil {
		c.entries = make(map[string]slaComplianceCacheEntry)
	}
	if cfgHash != "" && c.lastCfgHash != "" && c.lastCfgHash != cfgHash {
		clear(c.entries)
	}
	if cfgHash != "" {
		c.lastCfgHash = cfgHash
	}
	for k, e := range c.entries {
		if nowUTC.Before(e.createdAt) || !nowUTC.Before(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= slaComplianceCacheMaxEntries {
		var (
			victimKey string
			victimAt  time.Time
			hasVictim bool
		)
		for k, e := range c.entries {
			if !hasVictim || e.createdAt.Before(victimAt) || (e.createdAt.Equal(victimAt) && k < victimKey) {
				victimKey = k
				victimAt = e.createdAt
				hasVictim = true
			}
		}
		if hasVictim {
			delete(c.entries, victimKey)
		}
	}
	c.entries[key] = slaComplianceCacheEntry{
		result:    res,
		cfgHash:   cfgHash,
		createdAt: nowUTC,
		expiresAt: nowUTC.Add(slaComplianceCacheTTL),
	}
}
