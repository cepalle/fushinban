// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"os"
	"path"
	"strings"
	"time"
)

//go:embed templates/*.html
var templateFiles embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"icon":  icon,
	"row":   rowClass,
	"upper": strings.ToUpper,
	"add":   func(a, b int) int { return a + b },
	"dict":  dict,
	// hostservices returns the page of the services of a host, for the lists of hosts.
	"hostservices": func(listed bool, host string) string {
		if !listed {
			return ""
		}
		return to("status.cgi", "host", host)
	},
	// wml keeps a dollar from being taken for a variable of the phone.
	"wml": func(text string) string { return strings.ReplaceAll(text, "$", "$$") },
	"yesno": func(on bool) string {
		if on {
			return "Yes"
		}
		return "No"
	},
	"enabled": func(on bool) string {
		if on {
			return "ENABLED"
		}
		return "DISABLED"
	},
}).ParseFS(templateFiles, "templates/*.html"))

func dict(pairs ...any) (map[string]any, error) {
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: %v is not a name", pairs[i])
		}
		out[name] = pairs[i+1]
	}
	return out, nil
}

// rowClass alternates the class of rows.
func rowClass(prefix string, i int) string {
	if i%2 == 0 {
		return prefix + "Even"
	}
	return prefix + "Odd"
}

const imagesURL = "/nagios/images/"

// icon returns an image, with what it means.
func icon(name, meaning string) template.HTML {
	meaning = template.HTMLEscapeString(meaning)
	// #nosec G203 -- both values are escaped
	return template.HTML(fmt.Sprintf(`<img src='%s%s' border='0' width='20' height='20' alt='%s' title='%s'>`,
		imagesURL, template.HTMLEscapeString(name), meaning, meaning))
}

// link is an entry of the box of links under the title of a page.
type link struct{ URL, Text string }

// frame is what every page has around its content.
type frame struct {
	Site  *Site
	Class string // of the page, which is the name of its style sheet
	Title string // of the box on the left
	Links []link
	// NoHeader leaves out all but the content, and Embedded the envelope of the page too.
	NoHeader, Embedded bool
	Refresh            bool
	Data               any

	Header, Footer template.HTML // from SSI files
}

// Date is when the page was made, as Nagios writes it.
func (f *frame) Date() string { return f.Site.Now.Format("Mon Jan 2 15:04:05 MST 2006") }

// RefreshSeconds is 0 for a page that does not refresh itself.
func (f *frame) RefreshSeconds() int {
	if !f.Refresh {
		return 0
	}
	return int(f.Site.Config.RefreshRate / time.Second)
}

// page renders a template within the frame that the options ask for.
func (s *Site) page(name string, o Options, f frame) (*Page, error) {
	f.Site = s
	f.NoHeader = f.NoHeader || o.Has("noheader")
	f.Embedded = f.Embedded || o.Has("embedded")
	if !f.Embedded {
		f.Header, f.Footer = s.include(f.Class, "header"), s.include(f.Class, "footer")
	}
	content, err := execute(name, &f)
	if err != nil {
		return nil, err
	}
	body, err := execute("frame", struct {
		*frame
		Content template.HTML
	}{&f, template.HTML(content)}) // #nosec G203 -- rendered by a template, which escaped it
	if err != nil {
		return nil, err
	}
	p := &Page{ContentType: "text/html; charset=utf-8", Body: body}
	if f.Refresh {
		p.Refresh = s.Config.RefreshRate
	}
	return p, nil
}

func execute(name string, data any) ([]byte, error) {
	var out bytes.Buffer
	if err := templates.ExecuteTemplate(&out, name, data); err != nil {
		return nil, fmt.Errorf("render %s: %w", name, err)
	}
	return out.Bytes(), nil
}

const maxIncludeSize = 1 << 20

// include returns the files that an administrator has every page, or this one, begin or end
// with. Nagios also runs those that are programs: this does not.
func (s *Site) include(class, where string) template.HTML {
	if s.Config.HTMLPath == "" {
		return ""
	}
	root, err := os.OpenRoot(s.Config.HTMLPath)
	if err != nil {
		return ""
	}
	defer root.Close()
	var out strings.Builder
	for _, name := range []string{"common", class} {
		file := path.Join("ssi", name+"-"+where+".ssi")
		info, err := root.Stat(file)
		if err != nil || info.Mode()&0o111 != 0 && os.PathSeparator == '/' || info.Size() > maxIncludeSize {
			continue
		}
		if text, err := root.ReadFile(file); err == nil {
			out.Write(text)
		}
	}
	return template.HTML(out.String()) // #nosec G203 -- written by the administrator
}

// output returns what a plugin said, whose HTML only counts when cgi.cfg trusts it.
func (s *Site) output(text string) any {
	if s.Config.EscapeHTML {
		return text
	}
	return template.HTML(text) // #nosec G203 -- asked for by escape_html_tags=0
}

// External returns the address of a page that the configuration names. It comes from an
// administrator, who may use any scheme but those that run code.
func External(address string) template.URL {
	scheme, _, found := strings.Cut(strings.ToLower(strings.TrimSpace(address)), ":")
	if found {
		switch strings.TrimSpace(scheme) {
		case "javascript", "data", "vbscript":
			return "#"
		}
	}
	return template.URL(address) // #nosec G203 -- checked above, and escaped as an attribute
}

// message renders a page that only says something.
func (s *Site) message(o Options, class, title, text, more string) (*Page, error) {
	return s.page("message", o, frame{Class: class, Title: title, Data: struct{ Text, More string }{text, more}})
}

// Refused renders the answer to a user who asks for what they may not see.
func (s *Site) Refused(o Options, class, title, what string) (*Page, error) {
	return s.message(o, class, title,
		"It appears as though you do not have permission to view "+what+"...",
		"Ask your administrator for the rights to see it, or be made one of its contacts.")
}
