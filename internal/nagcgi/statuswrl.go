// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/cepalle/shinken-go/internal/domain"
)

// worldColors are the colours of hosts and of their names, by state.
var worldColors = map[domain.HostState][2]string{
	domain.HostUp:          {"0.2 1.0 0.2", "0 1 0"},
	domain.HostDown:        {"1.0 0.2 0.2", "1 0 0"},
	domain.HostUnreachable: {"1.0 0.2 0.2", "1 0 0"},
	domain.HostPending:     {"0.6 0.6 0.6", "0.6 0.6 0.6"},
}

// vrmlText writes a string of VRML.
func vrmlText(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < ' ' {
			return ' '
		}
		return r
	}, text)
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + `"`
}

type world struct{ strings.Builder }

func (w *world) add(format string, args ...any) { fmt.Fprintf(w, format, args...) }

// box draws a cube that leads to a page.
func (w *world) box(x, y, z, size float64, material, color, texture, description, address string) {
	w.add("Anchor {\nchildren [\nTransform {\ntranslation %.2f %.2f %.2f\nchildren [\nShape {\nappearance Appearance {\n", x, y, z)
	w.add("material %sMaterial {\nemissiveColor %s\ndiffuseColor %s\ntransparency 0.4\n}\n", material, color, color)
	if texture != "" {
		w.add("texture ImageTexture {\nurl %s\n}\n", vrmlText(texture))
	}
	w.add("}\ngeometry Box {\nsize %.2f %.2f %.2f\n}\n}\n]\n}\n]\ndescription %s\nurl %s\n}\n\n", size, size, size, vrmlText(description), vrmlText(address))
}

func (w *world) line(from, to *node, color string) {
	w.add("Shape {\nappearance Appearance {\nmaterial Material {\ndiffuseColor %s\nemissiveColor %s\n}\n}\n", color, color)
	w.add("geometry IndexedLineSet {\ncoord Coordinate {\npoint [ %.3f %.3f %.3f, %.3f %.3f %.3f ]\n}\ncoordIndex [ 0, 1, -1 ]\n}\n}\n\n",
		from.X, from.Y, from.Z, to.X, to.Y, to.Z)
}

// StatusWorld renders statuswrl.cgi, a map in three dimensions.
func (s *Site) StatusWorld(o Options) (*Page, error) {
	const spacing, processSize, hostSize = 5, 1.5, 0.5
	name := o.Get("host")
	layout := o.Int("layout", s.Config.WorldLayout)
	n := s.network(name, nil)
	if layout == layoutUser {
		placed := n.Nodes[:0]
		for _, h := range n.Nodes {
			if at, known := domain.Coordinates(s.details(h.Host.Name, "").Coords3D); known {
				h.X, h.Y, h.Z = at[0], at[1], at[2]
				placed = append(placed, h)
			}
		}
		n.Nodes, n.Root = placed, nil
	} else if n.place(layout) {
		n.Root.X, n.Root.Y = n.Root.X*spacing, -n.Root.Y*spacing
		for _, h := range n.Nodes {
			if h != n.Root {
				h.X, h.Y = h.X*spacing, -h.Y*spacing
			}
		}
	}
	var w world
	w.WriteString("#VRML V2.0 utf8\n\nWorldInfo {\ntitle \"Nagios 3-D Network Status View\"\n}\n\nBackground {\nskyColor 0.1 0.1 0.15\n}\n\n")
	left, right, bottom, top := 0.0, 0.0, 0.0, 0.0
	shown := make(map[*node]bool, len(n.Nodes))
	for i, h := range n.Nodes {
		if i == 0 {
			left, right, bottom, top = h.X, h.X, h.Y, h.Y
		}
		left, right, bottom, top = min(left, h.X), max(right, h.X), min(bottom, h.Y), max(top, h.Y)
		shown[h] = true
	}
	far := max(right-left, top-bottom, spacing) * 1.5
	x, y, z := (left+right)/2, (bottom+top)/2, far
	for option, at := range map[string]*float64{"viewx": &x, "viewy": &y, "viewz": &z} {
		if v, err := strconv.ParseFloat(o.Get(option), 64); err == nil && math.Abs(v) < 1e6 {
			*at = v
		}
	}
	w.add("Fog {\ncolor 0.1 0.1 0.15\nfogType \"EXPONENTIAL\"\nvisibilityRange %.2f\n}\n\n", max(far*2, z*2))
	w.add("Viewpoint {\nposition %.2f %.2f %.2f\nfieldOfView 0.78\ndescription \"Default Viewpoint\"\n}\n\n", x, y, z)
	w.WriteString("DEF ProblemTimer TimeSensor {\nloop TRUE\ncycleInterval 5\n}\n\n")
	if include := s.worldInclude(); include != "" {
		w.add("Inline {\nurl %s\n}\n\n", vrmlText(include))
	}
	if n.Root != nil && n.Root.Host == nil {
		shown[n.Root] = true
		w.box(n.Root.X, n.Root.Y, n.Root.Z, processSize, "", "0.5 0.5 0.5", "", "View Nagios Process Information", "extinfo.cgi?type=0")
	}
	for i, h := range n.Nodes {
		state := h.Host.State
		colors, known := worldColors[state]
		if !known {
			colors = worldColors[domain.HostPending]
		}
		texture := ""
		if image := s.details(h.Host.Name, "").VRMLImage; image != "" && !o.Has("notextures") {
			texture = imagesURL + "logos/" + url.PathEscape(image)
		}
		material := ""
		if state.IsProblem() {
			material = "DEF Problem" + strconv.Itoa(i) + " "
		}
		w.box(h.X, h.Y, h.Z, hostSize, material, colors[0], texture,
			"View status details for host '"+h.Host.Name+"' ("+h.Host.Alias+")", to("status.cgi", "host", h.Host.Name))
		if !o.Has("notext") {
			w.add("Transform {\ntranslation %.3f %.3f %.3f\nchildren [\nBillboard {\nchildren [\nShape {\nappearance Appearance {\nmaterial Material {\ndiffuseColor %s\n}\n}\n",
				h.X, h.Y+hostSize, h.Z, colors[1])
			w.add("geometry Text {\nstring [%s, %s, %s]\nfontStyle FontStyle {\nfamily \"TYPEWRITER\"\nsize 0.1\njustify \"MIDDLE\"\n}\n}\n}\n]\n}\n]\n}\n\n",
				vrmlText(h.Host.Name), vrmlText(h.Host.Alias), vrmlText(state.String()))
		}
		if material != "" { // the hosts in trouble blink
			w.add("ROUTE ProblemTimer.fraction_changed TO Problem%d.set_transparency\n\n", i)
		}
		if !o.Has("nolinks") {
			for _, parent := range h.Parents {
				if shown[parent] {
					w.line(parent, h, colors[0])
				}
			}
		}
	}
	return &Page{ContentType: "x-world/x-vrml", Body: []byte(w.String())}, nil
}

// worldInclude is the address of the file that statuswrl_include adds, when it is there.
func (s *Site) worldInclude() string {
	name := path.Base(strings.ReplaceAll(s.Config.WorldInclude, `\`, "/"))
	if s.Config.WorldInclude == "" || s.Config.HTMLPath == "" {
		return ""
	}
	root, err := os.OpenRoot(s.Config.HTMLPath)
	if err != nil {
		return ""
	}
	defer root.Close()
	if _, err := root.Stat(name); err != nil {
		return ""
	}
	return "/nagios/" + url.PathEscape(name)
}
