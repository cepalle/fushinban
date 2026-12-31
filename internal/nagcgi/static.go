// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	_ "embed"
	"path"
	"strings"
)

//go:embed static/common.css
var commonStyle []byte

// The shapes that the icons are made of, in a square of 20.
const (
	disc   = "<circle cx='10' cy='10' r='8' fill='%s'/>"
	tick   = "<path d='M5 10l4 4 7-8' fill='none' stroke='#fff' stroke-width='2.5'/>"
	cross  = "<path d='M6 6l8 8M14 6l-8 8' fill='none' stroke='#fff' stroke-width='2.5'/>"
	strike = "<path d='M3 17L17 3' stroke='#d63333' stroke-width='2.5'/>"
	bell   = "<path d='M10 2a5 5 0 0 0-5 5v5l-2 3h14l-2-3V7a5 5 0 0 0-5-5zM8 16h4a2 2 0 0 1-4 0z' fill='%s'/>"
	clock  = "<circle cx='10' cy='10' r='7' fill='#fff' stroke='%s' stroke-width='2'/><path d='M10 6v4l3 2' fill='none' stroke='%s' stroke-width='2'/>"
	page   = "<path d='M4 2h9l3 3v13H4z' fill='#fff' stroke='%s' stroke-width='1.5'/><path d='M7 8h6M7 11h6M7 14h4' stroke='%s' stroke-width='1.5'/>"
	arrow  = "<path d='%s' fill='#1f56a8'/>"
	mark   = "<path d='M10 5v6M10 13.5v2' stroke='#fff' stroke-width='2.5'/>"
)

const (
	okInk, badInk, warnInk, unknownInk = "#2ea043", "#d63333", "#e6a51a", "#e87d1e"
	plainInk, linkInk                  = "#6b7680", "#1f56a8"
)

func shape(form, ink string) string { return strings.ReplaceAll(form, "%s", ink) }

// drawings are the icons that the pages use, under the names that they have in Nagios. A browser
// goes by the type it is told, not by the name.
var drawings = map[string]string{
	"ack.gif":          shape(disc, linkInk) + tick,
	"action.gif":       "<path d='M11 1L4 11h5l-1 8 8-11h-6z' fill='" + unknownInk + "'/>",
	"command.png":      "<path d='M3 5l5 5-5 5M10 15h7' fill='none' stroke='" + plainInk + "' stroke-width='2.5'/>",
	"comment.gif":      "<path d='M2 3h16v11H9l-4 4v-4H2z' fill='" + linkInk + "'/><path d='M5 7h10M5 10h7' stroke='#fff' stroke-width='1.5'/>",
	"critical.png":     shape(disc, badInk) + mark,
	"delay.gif":        shape(clock, plainInk),
	"delete.gif":       "<path d='M4 6h12l-1 12H5zM3 3h5l1-1h2l1 1h5v2H3z' fill='" + badInk + "'/>",
	"detail.gif":       shape(page, plainInk),
	"disabled.gif":     shape(disc, badInk) + cross,
	"down.gif":         strings.ReplaceAll(arrow, "%s", "M4 7h12l-6 8z"),
	"downtime.gif":     shape(clock, unknownInk),
	"enabled.gif":      shape(disc, okInk) + tick,
	"flapping.gif":     "<path d='M2 12l3-6 4 8 4-8 5 6' fill='none' stroke='" + warnInk + "' stroke-width='2.5'/>",
	"history.gif":      shape(page, linkInk),
	"hostevent.gif":    "<rect x='2' y='3' width='16' height='11' fill='" + plainInk + "'/><path d='M7 17h6' stroke='" + plainInk + "' stroke-width='2'/>",
	"left.gif":         strings.ReplaceAll(arrow, "%s", "M13 4v12L5 10z"),
	"ndisabled.gif":    shape(bell, plainInk) + strike,
	"notes.gif":        shape(page, warnInk),
	"notify.gif":       shape(bell, linkInk),
	"passiveonly.gif":  shape(disc, plainInk) + "<path d='M8 15V5h3a3 3 0 0 1 0 6H8' fill='none' stroke='#fff' stroke-width='2'/>",
	"recovery.png":     shape(disc, okInk) + tick,
	"restart.gif":      "<path d='M15 5a7 7 0 1 0 2 5h-2a5 5 0 1 1-1.5-3.5L11 9h6V3z' fill='" + warnInk + "'/>",
	"right.gif":        strings.ReplaceAll(arrow, "%s", "M7 4v12l8-6z"),
	"serviceevent.gif": "<circle cx='10' cy='10' r='4' fill='#fff' stroke='" + plainInk + "' stroke-width='3'/><path d='M10 1v4M10 15v4M1 10h4M15 10h4' stroke='" + plainInk + "' stroke-width='3'/>",
	"start.gif":        strings.ReplaceAll(arrow, "%s", "M5 3v14l12-7z"),
	"status2.gif":      "<path d='M3 5h14M3 10h14M3 15h14' stroke='" + linkInk + "' stroke-width='2.5'/>",
	"status3.gif":      "<path d='M10 4v6M10 10L4 16M10 10l6 6' stroke='" + plainInk + "' stroke-width='1.5'/><circle cx='10' cy='4' r='3' fill='" + linkInk + "'/><circle cx='4' cy='16' r='3' fill='" + linkInk + "'/><circle cx='16' cy='16' r='3' fill='" + linkInk + "'/>",
	"stop.gif":         "<rect x='4' y='4' width='12' height='12' fill='" + badInk + "'/>",
	"tacdisabled.png":  shape(disc, badInk) + cross,
	"tacenabled.png":   shape(disc, okInk) + tick,
	"trends.gif":       "<path d='M2 17h16M3 14l4-5 4 3 6-8' fill='none' stroke='" + linkInk + "' stroke-width='2'/>",
	"unknown.png":      shape(disc, unknownInk) + "<path d='M7 8a3 3 0 1 1 3 3v1M10 14v2' fill='none' stroke='#fff' stroke-width='2'/>",
	"up.gif":           strings.ReplaceAll(arrow, "%s", "M4 13h12l-6-8z"),
	"warning.png":      "<path d='M10 2l9 16H1z' fill='" + warnInk + "'/>" + mark,
}

// logos are built-in host/service logos referenced by the demo configuration when no custom
// physical_html_path overrides them.
var logos = map[string]string{
	"router.svg":     "<rect x='2' y='6' width='16' height='8' rx='2' fill='" + linkInk + "'/><circle cx='6' cy='10' r='1.3' fill='#fff'/><circle cx='10' cy='10' r='1.3' fill='#fff'/><path d='M13 10h3' stroke='#fff' stroke-width='1.5'/>",
	"server.svg":     "<rect x='3' y='2' width='14' height='6' rx='1' fill='" + plainInk + "'/><rect x='3' y='10' width='14' height='6' rx='1' fill='" + plainInk + "'/><circle cx='6' cy='5' r='1' fill='#fff'/><circle cx='6' cy='13' r='1' fill='#fff'/>",
	"storefront.svg": "<path d='M3 8h14v9H3z' fill='none' stroke='" + linkInk + "' stroke-width='1.8'/><path d='M2 8l2-5h12l2 5z' fill='" + linkInk + "'/><rect x='8' y='12' width='4' height='5' fill='" + linkInk + "'/>",
}

// styles are the pages whose style sheet a site can replace.
var styles = map[string]bool{
	"avail": true, "cmd": true, "config": true, "extinfo": true, "histogram": true, "history": true, "notifications": true,
	"outages": true, "showlog": true, "status": true, "statusmap": true, "summary": true, "tac": true, "trends": true,
}

// Static returns a file that the pages use, by its path under /nagios/.
func Static(name string) (contentType string, body []byte, known bool) {
	dir, file := path.Split(name)
	switch dir {
	case "images/":
		drawing, known := drawings[file]
		if !known {
			return "", nil, false
		}
		return "image/svg+xml", []byte("<svg xmlns='http://www.w3.org/2000/svg' width='20' height='20' viewBox='0 0 20 20'>" + drawing + "</svg>"), true
	case "images/logos/":
		drawing, known := logos[file]
		if !known {
			return "", nil, false
		}
		return "image/svg+xml", []byte("<svg xmlns='http://www.w3.org/2000/svg' width='20' height='20' viewBox='0 0 20 20'>" + drawing + "</svg>"), true
	case "stylesheets/":
		style, isStyle := strings.CutSuffix(file, ".css")
		switch {
		case !isStyle:
			return "", nil, false
		case style == "common":
			return "text/css; charset=utf-8", commonStyle, true
		case styles[style]:
			return "text/css; charset=utf-8", []byte("/* All the rules are in common.css. */\n"), true
		}
	}
	return "", nil, false
}
