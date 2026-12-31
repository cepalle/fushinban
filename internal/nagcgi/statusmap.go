// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"cmp"
	"image"
	_ "image/gif"  // a format of the images of hosts
	_ "image/jpeg" // likewise
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/image/draw"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	mapTitle = "Network Map For "
	mapClass = "statusmap"
	// The size of an image of a host, and of what is around it.
	nodeSize, nodeWidth, nodeHeight = 40, 110, 95
	mapMargin                       = 50
	maxPixels                       = 16_000_000
)

var mapLayouts = []choice{
	{"0", "User-supplied coords", false}, {"1", "Depth layers", false}, {"2", "Collapsed tree", false}, {"3", "Balanced tree", false},
	{"4", "Circular", false}, {"5", "Circular (Marked Up)", false}, {"6", "Circular (Balloon)", false},
}

// networkMap is a network on a canvas.
type networkMap struct {
	*network
	Layout        int
	Width, Height int
	Scale         float64
	Background    image.Image
}

func (m *networkMap) at(h *node) (x, y int) { return int(h.X * m.Scale), int(h.Y * m.Scale) }

func (m *networkMap) scaled(size int) int { return max(int(float64(size)*m.Scale), 1) }

// networkMap places the hosts that the options ask for. problem tells why there is no map.
func (s *Site) networkMap(o Options) (m *networkMap, problem string) {
	name := o.Get("root")
	if host := o.Get("host"); host != "" && host != "all" {
		name = host
	}
	if name != "" && name != "all" && s.hosts[name] == nil {
		return nil, "There is no host '" + name + "', or you do not have the rights to see it."
	}
	m = &networkMap{Layout: o.Int("layout", s.Config.MapLayout), Scale: 1}
	if m.Layout < layoutUser || m.Layout > layoutBalloon {
		m.Layout = layoutMarked
	}
	keeps := s.layers(o)
	if m.Layout == layoutUser {
		m.placed(s, o, name, keeps)
		if len(m.Nodes) == 0 {
			return nil, "No host has a place on the map (2d_coords) in the configuration: choose another layout."
		}
	} else {
		m.network = s.network(name, keeps)
		if !m.place(m.Layout) {
			return nil, "No host is left to draw."
		}
		all := m.Nodes
		if m.Root.Host == nil {
			all = append([]*node{m.Root}, all...)
		}
		left, top, right, bottom := 0.0, 0.0, 0.0, 0.0
		for _, h := range all {
			left, right, top, bottom = min(left, h.X), max(right, h.X), min(top, h.Y), max(bottom, h.Y)
			if m.Layout == layoutMarked { // the whole circle, which is coloured
				left, right, top, bottom = min(left, -h.radius), max(right, h.radius), min(top, -h.radius), max(bottom, h.radius)
			}
		}
		for _, h := range all { // from cells to pixels, the place being the middle of the image
			h.X, h.Y = (h.X-left)*nodeWidth+mapMargin+nodeSize/2, (h.Y-top)*nodeHeight+mapMargin
		}
		m.Width, m.Height = int((right-left)*nodeWidth)+2*mapMargin+nodeSize, int((bottom-top)*nodeHeight)+2*mapMargin+nodeSize
	}
	if factor, err := strconv.ParseFloat(o.Get("scaling_factor"), 64); err == nil && factor > 0 && factor <= 10 {
		m.Scale = factor
	} else {
		if width := o.Int("max_width", 0); width > 0 {
			m.Scale = min(m.Scale, float64(width)/float64(m.Width))
		}
		if height := o.Int("max_height", 0); height > 0 {
			m.Scale = min(m.Scale, float64(height)/float64(m.Height))
		}
	}
	m.Width, m.Height = m.scaled(m.Width), m.scaled(m.Height)
	if m.Width > maxPixels/m.Height {
		return nil, "This map would be too large to draw: choose a host, a layer, or a smaller scale."
	}
	return m, ""
}

// placed keeps the hosts that the configuration places: all of them, or those around one.
func (m *networkMap) placed(s *Site, o Options, name string, keeps func(string) bool) {
	whole := s.network("", keeps)
	m.network = &network{}
	left, top, right, bottom := 0, 0, math.MaxInt, math.MaxInt
	if h := s.hosts[name]; h != nil {
		if x, y, known := flatCoordinates(h.Coords2D); known {
			const width, height = 1000, 800
			aside, above := o.Int("proximity_width", width)/2, o.Int("proximity_height", height)/2
			left, right, top, bottom = x-aside, x+aside, y-above, y+above
		}
	}
	for _, h := range whole.Nodes {
		x, y, known := flatCoordinates(h.Host.Coords2D)
		const farthest = 1 << 20
		if !known || x < left || x > right || y < top || y > bottom || x > farthest || y > farthest {
			continue
		}
		h.X, h.Y = float64(x+nodeSize/2), float64(y+nodeSize/2)
		m.Nodes = append(m.Nodes, h)
		m.Width, m.Height = max(m.Width, x+nodeSize+mapMargin), max(m.Height, y+nodeSize+mapMargin)
	}
	shown := make(map[*node]bool, len(m.Nodes))
	for _, h := range m.Nodes {
		shown[h] = true
	}
	for _, h := range m.Nodes {
		h.Parents = slices.DeleteFunc(h.Parents, func(parent *node) bool { return !shown[parent] })
	}
	if m.Background = s.logo(s.Config.MapBackground); m.Background != nil {
		size := m.Background.Bounds().Size()
		m.Width, m.Height = max(m.Width, size.X), max(m.Height, size.Y)
	}
}

// layers tells which hosts to draw, from the host groups that the options include or exclude.
func (s *Site) layers(o Options) func(string) bool {
	chosen := o["layer"]
	if len(chosen) == 0 {
		return nil
	}
	listed := make(map[string]bool)
	for _, g := range s.hostGroups() {
		if slices.Contains(chosen, g.Name) {
			for _, name := range g.Members {
				listed[name] = true
			}
		}
	}
	included := o.Get("layermode") == "include"
	return func(name string) bool { return listed[name] == included }
}

// logo reads an image of the directory of Nagios, nil when there is none that can be drawn.
func (s *Site) logo(name string) image.Image {
	const maxSide, maxBytes = 8192, 16 << 20
	if name == "" || s.Config.HTMLPath == "" {
		return nil
	}
	root, err := os.OpenRoot(s.Config.HTMLPath)
	if err != nil {
		return nil
	}
	defer root.Close()
	raw, err := root.Open(path.Join("images", "logos", name))
	if err != nil {
		return nil
	}
	defer raw.Close()
	if info, err := raw.Stat(); err != nil || info.Size() > maxBytes {
		return nil
	}
	size, _, err := image.DecodeConfig(raw)
	if err != nil || size.Width > maxSide || size.Height > maxSide {
		return nil
	}
	if _, err := raw.Seek(0, 0); err != nil {
		return nil
	}
	img, _, err := image.Decode(raw)
	if err != nil {
		return nil
	}
	return img
}

// drawing is the image of a map.
func (s *Site) drawing(m *networkMap, o Options) canvas {
	c := newCanvas(m.Width, m.Height)
	if m.Background != nil {
		size := m.Background.Bounds().Size()
		draw.ApproxBiLinear.Scale(c.Paletted, image.Rect(0, 0, m.scaled(size.X), m.scaled(size.Y)), m.Background, m.Background.Bounds(), draw.Over, nil)
	}
	pale := map[string]uint8{"DOWN": paleRed, "UNREACHABLE": paleRed, "CRITICAL": paleRed, "WARNING": paleYellow, "UNKNOWN": paleYellow}
	if m.Layout == layoutMarked {
		inks := make(map[*node]uint8, len(m.Nodes))
		for _, h := range m.Nodes {
			if inks[h] = pale[s.worst(h.Host)]; inks[h] == 0 {
				inks[h] = paleGreen
			}
		}
		c.sectors(m, func(h *node) uint8 { return inks[h] })
	}
	if !o.Has("nolinks") {
		for _, h := range m.Nodes {
			x, y := m.at(h)
			for _, parent := range h.Parents {
				ink := uint8(black)
				if h.Host.State != domain.HostUp && h.Host.LastCheck != nil {
					ink = stateInks[h.Host.State.String()]
				}
				px, py := m.at(parent)
				c.line(px, py, x, y, ink)
			}
		}
	}
	writes := !o.Has("notext") && m.Scale >= 0.5
	half := max(m.scaled(nodeSize)/2, 2)
	if m.Root != nil && m.Root.Host == nil {
		x, y := m.at(m.Root)
		c.disc(x, y, half*2/3, blue)
		if writes {
			c.centered(x, y+half, "Monitoring", black)
		}
	}
	icons := make(map[string]image.Image)
	for _, h := range m.Nodes {
		x, y := m.at(h)
		state, ink := h.Host.State.String(), stateInks[h.Host.State.String()]
		if h.Host.LastCheck == nil {
			state, ink = "PENDING", grey
		}
		if !o.Has("nohighlights") && h.Host.State != domain.HostUp && h.Host.LastCheck != nil {
			c.disc(x, y, half+m.scaled(6), ink)
			c.disc(x, y, half+m.scaled(2), white)
		}
		name := s.details(h.Host.Name, "").MapImage
		icon, read := icons[name]
		if !read {
			icon = s.logo(name)
			if icon == nil { // the images of the map of Nagios have a twin that others can read
				icon = s.logo(strings.TrimSuffix(name, path.Ext(name)) + ".png")
			}
			icons[name] = icon
		}
		if icon != nil {
			draw.ApproxBiLinear.Scale(c.Paletted, image.Rect(x-half, y-half, x+half, y+half), icon, icon.Bounds(), draw.Over, nil)
		} else {
			c.disc(x, y, half*2/3, ink)
		}
		if writes {
			c.centered(x, y+half, h.Host.Name, black)
			c.centered(x, y+half+13, stateLabel(state), max(ink, black))
		}
	}
	return c
}

// sectors colours what each host of a circular map has of its ring, and all that is behind it.
func (c canvas) sectors(m *networkMap, inkOf func(*node) uint8) {
	const flat = float64(nodeHeight) / nodeWidth
	var rings [][]*node // each by angle, which is the order of the nodes
	for _, h := range m.Nodes {
		if h == m.Root {
			continue
		}
		if len(rings) == 0 || rings[len(rings)-1][0].Depth != h.Depth {
			rings = append(rings, nil)
		}
		rings[len(rings)-1] = append(rings[len(rings)-1], h)
	}
	if len(rings) == 0 {
		return
	}
	border := func(i int) float64 { // where a ring begins
		if i == 0 {
			return rings[0][0].radius / 2
		}
		return (rings[i-1][0].radius + rings[min(i, len(rings)-1)][0].radius) / 2
	}
	last := rings[len(rings)-1][0].radius
	rx, ry := m.at(m.Root)
	unit := nodeWidth * m.Scale
	for y := range c.Rect.Dy() {
		for x := range c.Rect.Dx() {
			fx, fy := float64(x-rx)/unit, float64(y-ry)/unit/flat
			distance := math.Hypot(fx, fy)
			if distance < border(0) || distance > last+0.5 {
				continue
			}
			ring := len(rings) - 1
			for ring > 0 && distance < border(ring) {
				ring--
			}
			angle := math.Atan2(fx, -fy)
			if angle < 0 {
				angle += 2 * math.Pi
			}
			i, _ := slices.BinarySearchFunc(rings[ring], angle, func(h *node, angle float64) int { return cmp.Compare(h.to, angle) })
			if i < len(rings[ring]) && rings[ring][i].from <= angle {
				c.SetColorIndex(x, y, inkOf(rings[ring][i]))
			}
		}
	}
}

type mapPage struct {
	Problem   string
	Image     string
	Areas     []area
	Hidden    []hidden
	Layouts   []choice
	Layers    []choice
	Include   bool
	NoPopups  bool
	ScaleText string
}

// StatusMap renders statusmap.cgi, or its image when the option createimage is there.
func (s *Site) StatusMap(o Options) (*Page, error) {
	name := "All Hosts"
	if host := o.Get("host"); host != "" && host != "all" {
		name = "Host '" + host + "'"
	}
	m, problem := s.networkMap(o)
	if o.Has("createimage") {
		if problem != "" {
			c := newCanvas(textWidth(problem)+20, 40)
			c.text(10, 13, problem, black)
			return c.page()
		}
		return s.drawing(m, o).crop(o).page()
	}
	layout := s.Config.MapLayout
	if m != nil {
		layout = m.Layout
	}
	d := mapPage{
		Problem: problem, Include: o.Get("layermode") == "include", NoPopups: o.Has("nopopups"), ScaleText: o.Get("scaling_factor"),
		Layouts: o.selected("layout", strconv.Itoa(layout), mapLayouts), Hidden: remember(o, "layout", "layer", "layermode", "nopopups", "scaling_factor"),
	}
	for _, g := range s.hostGroups() {
		d.Layers = append(d.Layers, choice{g.Name, g.Alias, slices.Contains(o["layer"], g.Name)})
	}
	if m != nil {
		d.Image = with(o, "statusmap.cgi", "createimage", "", "time", unixText(s.Now))
		const most = 5000
		half := max(m.scaled(nodeSize)/2, 2)
		children := make(map[*node]int)
		for _, h := range m.Nodes {
			for _, parent := range h.Parents {
				children[parent]++
			}
		}
		for _, h := range m.Nodes[:min(len(m.Nodes), most)] {
			x, y := m.at(h)
			a := area{X0: x - half, Y0: y - half, X1: x + half, Y1: y + half + 26, URL: with(o, "statusmap.cgi", "host", h.Host.Name)}
			if m.Root == h || o.Get("host") == h.Host.Name { // chosen twice, the host itself
				a.URL = to("status.cgi", "host", h.Host.Name)
			}
			if !d.NoPopups {
				a.Title = s.popup(h, children[h])
			}
			d.Areas = append(d.Areas, a)
		}
	}
	links := []link{
		{to("status.cgi", "host", "all"), "View Status Detail For All Hosts"},
		{to("status.cgi", "hostgroup", "all"), "View Status Overview For All Hosts"},
	}
	if name != "All Hosts" {
		links = append([]link{
			{to("statusmap.cgi", "host", "all"), "View Status Map For All Hosts"},
			{to("status.cgi", "host", o.Get("host")), "View Status Detail For This Host"},
		}, links...)
	}
	return s.page(mapClass, o, frame{Class: mapClass, Title: mapTitle + name, Links: links, Refresh: true, Data: d})
}

// crop keeps the window of an image that the options ask for.
func (c canvas) crop(o Options) canvas {
	width, height := o.Int("canvas_width", 0), o.Int("canvas_height", 0)
	x, y := max(o.Int("canvas_x", 0), 0), max(o.Int("canvas_y", 0), 0)
	if width <= 0 || height <= 0 || width > c.Rect.Dx() && height > c.Rect.Dy() {
		return c
	}
	window := image.Rect(x, y, x+min(width, c.Rect.Dx()), y+min(height, c.Rect.Dy())).Intersect(c.Rect)
	if window.Empty() {
		return c
	}
	if part, ok := c.SubImage(window).(*image.Paletted); ok {
		return canvas{part}
	}
	return c
}

// popup tells about a host of the map.
func (s *Site) popup(h *node, children int) string {
	st := h.Host.AsService()
	var parents []string
	for _, parent := range h.Host.Parents {
		if s.hosts[parent] != nil {
			parents = append(parents, parent)
		}
	}
	counts := make(map[string]int)
	for _, svc := range s.services[h.Host.Name] {
		state := svc.State.String()
		if svc.LastCheck == nil {
			state = "PENDING"
		}
		counts[state]++
	}
	var services []string
	for _, state := range []string{"OK", "WARNING", "UNKNOWN", "CRITICAL", "PENDING"} {
		if counts[state] > 0 {
			services = append(services, strconv.Itoa(counts[state])+" "+strings.ToLower(state))
		}
	}
	or := func(text, instead string) string {
		if text == "" {
			return instead
		}
		return text
	}
	state := h.Host.State.String()
	if h.Host.LastCheck == nil {
		state = "PENDING"
	}
	return strings.Join([]string{
		"Name: " + h.Host.Name, "Alias: " + h.Host.Alias, "Address: " + h.Host.Address, "State: " + stateLabel(state),
		"Status Information: " + h.Host.Output, "State Duration: " + s.lasting(st), "Last Status Check: " + s.time(h.Host.LastCheck),
		"Last State Change: " + s.time(h.Host.LastStateChange), "Parent Host(s): " + or(strings.Join(parents, ", "), "None (This is a root host)"),
		"Immediate Child Hosts: " + strconv.Itoa(children), "Services: " + or(strings.Join(services, ", "), "None"),
	}, "\n")
}
