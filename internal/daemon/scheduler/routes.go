// SPDX-License-Identifier: AGPL-3.0-or-later

package scheduler

import "strings"

// workRoute tells which workers may take an item: those of the realm that carry the tag.
type workRoute struct {
	realm string // "all" when every realm may take it
	tag   string // "" for an item without tag
}

func newWorkRoute(realm, tag string) workRoute {
	r := workRoute{realm: normalizeRealmKey(realm), tag: strings.ToLower(strings.TrimSpace(tag))}
	if r.tag == "none" {
		r.tag = ""
	}
	return r
}

// servedBy reports whether a worker of realm key workerRealm carrying workerTags may take items
// of this route.
func (r workRoute) servedBy(workerRealm string, workerTags []string) bool {
	return (workerRealm == "all" || r.realm == workerRealm || r.realm == "all") && matchesTag(r.tag, workerTags)
}

func normalizeRealmKey(realm string) string {
	r := strings.ToLower(strings.TrimSpace(realm))
	if r == "" {
		return "all"
	}
	return r
}

// matchesTag reports whether a worker carrying workerTags takes the items tagged itemTag, as
// poller_tag and reactionner_tag mean it. A tag keeps an item to the workers that carry it, and
// a worker with tags leaves the items without tag to the others, unless it also carries "None".
// "Any" matches everything on both sides.
func matchesTag(itemTag string, workerTags []string) bool {
	tag := strings.TrimSpace(itemTag)
	if strings.EqualFold(tag, "any") {
		return true
	}
	untagged := tag == "" || strings.EqualFold(tag, "none")
	if len(workerTags) == 0 {
		return untagged
	}
	for _, wt := range workerTags {
		w := strings.TrimSpace(wt)
		if strings.EqualFold(w, "any") {
			return true
		}
		if untagged && (w == "" || strings.EqualFold(w, "none")) {
			return true
		}
		if !untagged && strings.EqualFold(w, tag) {
			return true
		}
	}
	return false
}
