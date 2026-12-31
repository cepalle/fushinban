// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"maps"
	"strings"
)

// isTargetExpression reports whether a list of groups or templates is an expression of Shinken, such
// as "linux&(prod|qualif)&!dmz", and not just names separated by commas.
func isTargetExpression(raw string) bool { return strings.ContainsAny(raw, "&|()") }

type stringSet map[string]struct{}

// evalTargetExpression returns the hosts an expression stands for: "," and "|" add, "&" and "+" keep
// what is on both sides, "!" removes. resolve gives the hosts of a name.
// negated tells that the expression only says which hosts to leave out.
func evalTargetExpression(raw string, resolve func(name string) []string) (set stringSet, negated bool, err error) {
	p := &targetParser{src: raw, resolve: resolve}
	set, negated, err = p.any(0)
	if err != nil {
		return nil, false, err
	}
	if p.pos < len(p.src) {
		return nil, false, fmt.Errorf("invalid expression %q: unexpected %q", raw, p.src[p.pos:])
	}
	return set, negated, nil
}

type targetParser struct {
	src     string
	pos     int
	resolve func(name string) []string
}

const maxTargetDepth = 64

func (p *targetParser) peek() byte {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

// any reads alternatives. It reports a lone "!name" as negated, for the caller to remove it.
func (p *targetParser) any(depth int) (set stringSet, negated bool, err error) {
	return p.list(depth, ",|", p.all, func(into, from stringSet, _ bool) stringSet {
		for h := range from {
			into[h] = struct{}{}
		}
		return into
	})
}

func (p *targetParser) all(depth int) (set stringSet, negated bool, err error) {
	return p.list(depth, "&+", p.item, func(into, from stringSet, first bool) stringSet {
		if first {
			return from
		}
		for h := range into {
			if _, ok := from[h]; !ok {
				delete(into, h)
			}
		}
		return into
	})
}

// list reads items up to something else than a separator. What is negated is removed at the end.
func (p *targetParser) list(depth int, separators string, item func(int) (stringSet, bool, error), combine func(into, from stringSet, first bool) stringSet) (stringSet, bool, error) {
	result := stringSet{}
	var removed []stringSet
	kept := 0
	for {
		set, negated, err := item(depth)
		if err != nil {
			return nil, false, err
		}
		if negated {
			removed = append(removed, set)
		} else {
			result = combine(result, set, kept == 0)
			kept++
		}
		if c := p.peek(); c == 0 || strings.IndexByte(separators, c) < 0 {
			break
		}
		p.pos++
	}
	if kept == 0 {
		for _, set := range removed {
			maps.Copy(result, set)
		}
		return result, true, nil
	}
	for _, set := range removed {
		for h := range set {
			delete(result, h)
		}
	}
	return result, false, nil
}

func (p *targetParser) item(depth int) (stringSet, bool, error) {
	if depth > maxTargetDepth {
		return nil, false, fmt.Errorf("invalid expression %q: too many parentheses", p.src)
	}
	switch p.peek() {
	case '!':
		p.pos++
		set, negated, err := p.item(depth + 1)
		return set, !negated, err
	case '(':
		p.pos++
		set, negated, err := p.any(depth + 1)
		if err != nil {
			return nil, false, err
		}
		if p.peek() != ')' {
			return nil, false, fmt.Errorf("invalid expression %q: missing )", p.src)
		}
		p.pos++
		return set, negated, nil
	}
	end := strings.IndexAny(p.src[p.pos:], ",|&+()!")
	if end < 0 {
		end = len(p.src) - p.pos
	}
	name := strings.TrimSpace(p.src[p.pos : p.pos+end])
	p.pos += end
	if name == "" {
		return nil, false, fmt.Errorf("invalid expression %q: a name is missing", p.src)
	}
	set := stringSet{}
	for _, h := range p.resolve(name) {
		set[h] = struct{}{}
	}
	return set, false, nil
}
