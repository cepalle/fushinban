// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/domain"
)

// Count is a number of objects in the header of an "of:" expression: "2", "50%", "-1" (all but
// one) or "-10%" (all but 10%). "0" stands for all of them.
type Count struct {
	N       int
	Percent bool
}

func (c Count) String() string {
	if c.Percent {
		return strconv.Itoa(c.N) + "%"
	}
	return strconv.Itoa(c.N)
}

// reached reports whether found objects among total are enough.
func (c Count) reached(found, total int) bool {
	n := c.N
	if c.Percent {
		if n < 0 {
			n = max(100+n, 0)
		}
		return float64(found)*100 >= float64(n)*float64(total)
	}
	switch {
	case n == 0:
		n = total
	case n < 0:
		n = max(total+n, 0)
	}
	return found >= n
}

// ThresholdNode is "N of: ..." or "A,B,C of: ...".
type ThresholdNode struct {
	OK Count
	// Warning and Critical are only used by the "A,B,C of:" form.
	Warning, Critical Count
	Triple            bool
	Items             []Node
	// List marks items separated by commas, a form that Shinken does not have. Its result
	// degrades step by step, and a selector among others counts for each object it picks.
	List bool
}

func (t ThresholdNode) nodeMarker() {}
func (t ThresholdNode) String() string {
	parts := make([]string, len(t.Items))
	for i, it := range t.Items {
		switch v := it.(type) {
		case ThresholdNode:
			parts[i] = "(" + v.String() + ")"
		case RefNode:
			if t.List && v.HostPattern == "" && v.ServicePattern != "" {
				parts[i] = "(" + v.String() + ")"
			} else {
				parts[i] = v.String()
			}
		default:
			parts[i] = it.String()
		}
	}
	sep := " & "
	if t.List {
		sep = ", "
	}
	return t.header() + " of: " + strings.Join(parts, sep)
}

func (t *ThresholdNode) header() string {
	if t.Triple {
		return t.OK.String() + "," + t.Warning.String() + "," + t.Critical.String()
	}
	return t.OK.String()
}

// tally counts objects by state.
type tally struct{ ok, warn, crit, unknown int }

func (t *tally) add(s domain.ServiceState) {
	switch s {
	case domain.ServiceOK:
		t.ok++
	case domain.ServiceWarning:
		t.warn++
	case domain.ServiceCritical:
		t.crit++
	default:
		t.unknown++
	}
}

// judge returns the state of an "of:" expression whose items are in the states of t.
func (n *ThresholdNode) judge(t tally) domain.ServiceState {
	total := t.ok + t.warn + t.crit + t.unknown
	if n.List {
		switch {
		case n.OK.reached(t.ok, total):
			return domain.ServiceOK
		case n.OK.reached(t.ok+t.warn, total):
			return domain.ServiceWarning
		case n.OK.reached(t.ok+t.warn+t.unknown, total):
			return domain.ServiceUnknown
		default:
			return domain.ServiceCritical
		}
	}
	// As in Shinken, the worst state that applies wins. Without any, "N of:" takes the worst state
	// of the items and "A,B,C of:" is OK.
	warning, critical := n.Warning, n.Critical // 0, all of them, in the simple form
	switch {
	case critical.reached(t.crit, total):
		return domain.ServiceCritical
	case warning.reached(t.warn+t.crit, total):
		return domain.ServiceWarning
	case n.OK.reached(t.ok, total) || n.Triple:
		return domain.ServiceOK
	case t.crit > 0:
		return domain.ServiceCritical
	case t.unknown > 0:
		return domain.ServiceUnknown
	default:
		return domain.ServiceWarning
	}
}

var (
	thresholdHeader          = regexp.MustCompile(`(?i)^(-?\d+%?)(?:,(-?\d+%?),(-?\d+%?))? *of:`)
	malformedThresholdHeader = regexp.MustCompile(`(?i)^-?\d+%?(?:,-?\d*%?)+ *of:`)
)

// tryParseThresholdHeader reads "N of:" or "A,B,C of:". It leaves the position untouched and
// returns nil when there is no such header.
func (p *parser) tryParseThresholdHeader() (*ThresholdNode, error) {
	p.skipWS()
	rest := p.src[p.pos:]
	if rest == "" || (rest[0] != '-' && (rest[0] < '0' || rest[0] > '9')) {
		return nil, nil
	}
	m := thresholdHeader.FindStringSubmatch(rest)
	if m == nil {
		if bad := malformedThresholdHeader.FindString(rest); bad != "" {
			return nil, fmt.Errorf("invalid threshold header %q (expected N of: or A,B,C of:)", bad)
		}
		return nil, nil
	}
	node := &ThresholdNode{Triple: m[2] != "" && m[3] != ""}
	counts := []*Count{&node.OK}
	if node.Triple {
		counts = append(counts, &node.Warning, &node.Critical)
	}
	for i, c := range counts {
		num, percent := strings.CutSuffix(m[i+1], "%")
		n, err := strconv.Atoi(num)
		if err != nil || n > math.MaxInt32 || n < math.MinInt32 {
			return nil, fmt.Errorf("invalid threshold count %q", m[i+1])
		}
		*c = Count{N: n, Percent: percent}
	}
	p.pos += len(m[0])
	return node, nil
}

// parseThresholdBody reads the items of an "of:" expression. As in Shinken, it goes up to the end of
// the parentheses it is in, and "&" and "|" both separate items: "2 of: a & b & c". The commas of
// "2 of: a, b, c" separate items too.
func (p *parser) parseThresholdBody(node *ThresholdNode) (Node, error) {
	if !p.itemsAreList() {
		for {
			item, err := p.parseUnary()
			if err != nil {
				return nil, err
			}
			node.Items = append(node.Items, item)
			if c := p.peek(); c != '&' && c != '|' {
				break
			}
			p.pos++
		}
		return *node, node.checkCount()
	}
	node.List = true
	if !node.OK.Percent && node.OK.N == 0 {
		return nil, fmt.Errorf("threshold count must be positive, got 0")
	}
	for {
		item, err := p.parseThresholdItem()
		if err != nil {
			return nil, err
		}
		node.Items = append(node.Items, item)
		if p.peek() != ',' {
			break
		}
		p.pos++
	}
	return *node, node.checkCount()
}

// checkCount refuses to wait for more items than there are.
func (t *ThresholdNode) checkCount() error {
	if t.Triple || t.OK.Percent || t.OK.N <= len(t.Items) {
		return nil
	}
	for _, it := range t.Items {
		if _, _, ok := unwrapThresholdWildcardRef(it); ok && (t.List || len(t.Items) == 1) {
			return nil // how many objects it picks is not known yet
		}
	}
	return fmt.Errorf("threshold %d exceeds item count %d", t.OK.N, len(t.Items))
}

// itemsAreList tells whether the items that follow are separated by commas. One comma between two
// "&" or "|" is the one of a "host,service".
func (p *parser) itemsAreList() bool {
	depth, commas, cuts := 0, 0, 0
	loose := false // a comma that cannot be the one of a "host,service"
	hasSpaceComma := false
	most := 0
scan:
	for i := p.pos; i < len(p.src); i++ {
		switch p.src[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				break scan
			}
			depth--
			// What follows a closing parenthesis cannot be a service.
			if depth == 0 && strings.HasPrefix(strings.TrimLeft(p.src[i+1:], " \t"), ",") {
				loose = true
			}
		case ',':
			if depth == 0 {
				commas++
				most = max(most, commas)
				if i+1 < len(p.src) && (p.src[i+1] == ' ' || p.src[i+1] == '\t') {
					hasSpaceComma = true
				}
				next := strings.TrimLeft(p.src[i+1:], " \t")
				if strings.HasPrefix(next, "(") || strings.HasPrefix(next, "!") {
					loose = true
				}
			}
		case '&', '|':
			if depth == 0 {
				cuts++
				commas = 0
			}
		}
	}
	if hasSpaceComma && cuts == 0 {
		loose = true
	}
	return loose || most > 1
}
