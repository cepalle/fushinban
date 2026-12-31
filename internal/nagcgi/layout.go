// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// The values of the option layout, for statusmap.cgi and for statuswrl.cgi.
const (
	layoutUser = iota
	layoutDepth
	layoutCollapsed
	layoutBalanced
	layoutCircular
	layoutMarked
	layoutBalloon
)

// node is a host on a map, or the monitoring itself when Host is nil.
type node struct {
	Host     *domain.HostStatus
	Parents  []*node // those shown
	Children []*node // those placed under it: the first parent has them
	Depth    int
	leaves   int
	X, Y, Z  float64
	// angles and radius of its part, in circular layouts
	from, to, radius float64
}

// network is what a map shows, from its root.
type network struct {
	Root  *node // nil when each host has its own place
	Nodes []*node
}

// network selects the hosts of a map: all of them, or one and those behind it.
func (s *Site) network(name string, keeps func(string) bool) *network {
	nodes := make(map[string]*node, len(s.State.Hosts))
	n := &network{Root: &node{}}
	for i := range s.State.Hosts {
		h := &s.State.Hosts[i]
		if keeps == nil || keeps(h.Name) {
			nodes[h.Name] = &node{Host: h, Depth: -1}
		}
	}
	children := make(map[string][]*node, len(nodes))
	var level []*node
	for i := range s.State.Hosts { // by name, for the same map each time
		child := nodes[s.State.Hosts[i].Name]
		if child == nil {
			continue
		}
		for _, parent := range child.Host.Parents {
			if nodes[parent] != nil {
				child.Parents = append(child.Parents, nodes[parent])
				children[parent] = append(children[parent], child)
			}
		}
		if len(child.Parents) == 0 {
			level = append(level, child)
		}
	}
	if name == "" || name == "all" {
		for _, h := range level {
			h.Parents = []*node{n.Root}
		}
		n.Root.Children = level
	} else if n.Root = nodes[name]; n.Root == nil {
		return &network{}
	} else {
		level = []*node{n.Root}
	}
	for depth := n.Root.Depth + 1; len(level) > 0; depth++ {
		var next []*node
		for _, h := range level {
			h.Depth = depth
			n.Nodes = append(n.Nodes, h)
		}
		for _, h := range level {
			for _, child := range children[h.Host.Name] {
				if child.Depth < 0 && child != n.Root {
					child.Depth = depth + 1
					h.Children = append(h.Children, child)
					next = append(next, child)
				}
			}
		}
		level = next
	}
	return n
}

// place gives each node its place, in cells whose origin is the root. It returns false when the
// layout takes the places of the configuration and there are none.
func (n *network) place(layout int) bool {
	if n.Root == nil {
		return false
	}
	n.Root.count()
	switch layout {
	case layoutDepth:
		var rows [][]*node
		for _, h := range n.Nodes {
			for len(rows) <= h.Depth {
				rows = append(rows, nil)
			}
			rows[h.Depth] = append(rows[h.Depth], h)
		}
		for depth, row := range rows {
			for i, h := range row {
				h.X, h.Y = float64(i)-float64(len(row)-1)/2, float64(depth)
			}
		}
	case layoutCollapsed:
		n.Root.collapse(0, make(map[int]float64))
	case layoutBalanced:
		n.Root.balance(-float64(n.Root.leaves) / 2)
	case layoutBalloon:
		n.Root.inflate()
		n.Root.blow(0, 0, 0)
	default:
		n.circle()
	}
	return true
}

func (h *node) count() int {
	h.leaves = 0
	for _, child := range h.Children {
		h.leaves += child.count()
	}
	h.leaves = max(h.leaves, 1)
	return h.leaves
}

// balance gives each host the width of all that is behind it.
func (h *node) balance(left float64) {
	h.X, h.Y = left+float64(h.leaves)/2, float64(h.Depth)
	for _, child := range h.Children {
		child.balance(left)
		left += float64(child.leaves)
	}
}

// collapse puts each host as close to under its parent as the hosts already there let it.
func (h *node) collapse(center float64, ends map[int]float64) {
	h.X, h.Y = center, float64(h.Depth)
	if len(h.Children) == 0 {
		return
	}
	left := center - float64(len(h.Children)-1)/2
	if end, taken := ends[h.Depth+1]; taken {
		left = max(left, end+1)
	}
	for i := range h.Children {
		ends[h.Depth+1] = left + float64(i)
	}
	for i, child := range h.Children {
		child.collapse(left+float64(i), ends)
	}
}

// circle puts the hosts on rings around the root, each in front of those behind it.
func (n *network) circle() {
	widest := make(map[int]int)
	for _, h := range n.Nodes {
		widest[h.Depth]++
	}
	rings := make(map[int]float64)
	n.Root.from, n.Root.to = 0, 2*math.Pi
	narrowest := make(map[int]float64) // the smallest part of a ring that a host has
	var spread func(h *node)
	spread = func(h *node) {
		from := h.from
		for _, child := range h.Children {
			child.from = from
			from += (h.to - h.from) * float64(child.leaves) / float64(h.leaves)
			child.to = from
			if width := child.to - child.from; narrowest[child.Depth] == 0 || width < narrowest[child.Depth] {
				narrowest[child.Depth] = width
			}
			spread(child)
		}
	}
	spread(n.Root)
	radius := 0.0
	for depth := n.Root.Depth + 1; widest[depth] > 0; depth++ {
		const spacing = 1.3
		radius = max(radius+spacing, min(1/narrowest[depth], float64(widest[depth])))
		rings[depth] = radius
	}
	for _, h := range n.Nodes {
		if h == n.Root {
			continue
		}
		h.radius = rings[h.Depth]
		middle := (h.from + h.to) / 2
		h.X, h.Y = h.radius*math.Sin(middle), -h.radius*math.Cos(middle)
	}
}

// inflate computes the radius that a host takes with all that is behind it.
func (h *node) inflate() {
	const alone = 0.6
	h.radius = alone
	if len(h.Children) == 0 {
		return
	}
	around, largest := 0.0, 0.0
	for _, child := range h.Children {
		child.inflate()
		around += 2 * child.radius
		largest = max(largest, child.radius)
	}
	h.to = max(around/(2*math.Pi)*1.1, alone+largest) // the distance of its children
	h.radius = h.to + largest
}

func (h *node) blow(x, y, towards float64) {
	h.X, h.Y = x, y
	around := 0.0
	for _, child := range h.Children {
		around += 2 * child.radius
	}
	angle := towards
	for i, child := range h.Children {
		if i > 0 {
			angle += 2 * math.Pi * child.radius / around
		}
		child.blow(x+h.to*math.Sin(angle), y-h.to*math.Cos(angle), angle)
		angle += 2 * math.Pi * child.radius / around
	}
}

// flatCoordinates reads the place of a host on the map, as "x,y".
func flatCoordinates(raw string) (x, y int, known bool) {
	first, second, found := strings.Cut(raw, ",")
	x, errX := strconv.Atoi(strings.TrimSpace(first))
	y, errY := strconv.Atoi(strings.TrimSpace(second))
	return x, y, found && errX == nil && errY == nil && x >= 0 && y >= 0
}

// worst returns the state that a host counts for on a map: that of its services when it is up.
func (s *Site) worst(h *domain.HostStatus) string {
	if h.State != domain.HostUp {
		return h.State.String()
	}
	severity := []string{"OK", "UNKNOWN", "WARNING", "CRITICAL"}
	worst := 0
	for _, svc := range s.services[h.Name] {
		worst = max(worst, slices.Index(severity, svc.State.String()))
	}
	return cmp.Or(severity[worst], "OK")
}
