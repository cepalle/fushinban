// SPDX-License-Identifier: AGPL-3.0-or-later

// Package nagcgi renders the web pages of Nagios: status.cgi, extinfo.cgi, cmd.cgi and the
// others. The addresses, the options, the names of the classes and the columns are those of
// Nagios, for the tools that read these pages and for the bookmarks that lead to them.
package nagcgi

import (
	"bufio"
	"cmp"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/catalog"
)

// Config is what cgi.cfg asks for.
type Config struct {
	RefreshRate     time.Duration // 0 for pages that do not refresh themselves
	ResultLimit     int           // rows a page, 0 for all of them
	ActionURLTarget string
	NotesURLTarget  string
	// HTMLPath is the directory of the images, style sheets and SSI files of Nagios, "" for
	// those built in.
	HTMLPath string
	// EscapeHTML is unset for plugins that are trusted to write HTML.
	EscapeHTML      bool
	AckNotSticky    bool // boxes left unchecked in the form that acknowledges
	AckNotSent      bool
	TacHardOnly     bool
	SearchAddresses bool
	SearchAliases   bool
	MapLayout       int
	MapBackground   string // an image, for the layout that the configuration places
	WorldLayout     int
	WorldInclude    string
	// Sounds are played by the pages when there is such a problem, by class of state.
	Sounds    map[string]string
	SplunkURL string // "" when the integration is not enabled

	// Ignored are the directives set that change nothing here.
	Ignored []string

	grants map[string]*grant
}

// grant names the contacts something is allowed to, by themselves or by their groups.
type grant struct{ contacts, groups []string }

func (g *grant) covers(user string, cat *catalog.Catalog) bool {
	if g == nil || user == "" {
		return false
	}
	return slices.Contains(g.contacts, "*") || slices.Contains(g.contacts, user) ||
		slices.ContainsFunc(g.groups, func(group string) bool {
			return group == "*" || cat.InGroup(user, group)
		})
}

// DefaultConfig is what the pages do without cgi.cfg.
func DefaultConfig() *Config {
	const refresh, limit, balanced = 90 * time.Second, 100, 5
	return &Config{
		RefreshRate: refresh, ResultLimit: limit, ActionURLTarget: "_blank", NotesURLTarget: "_blank",
		EscapeHTML: true, SearchAddresses: true, SearchAliases: true,
		MapLayout: balanced, WorldLayout: 4, Sounds: map[string]string{}, grants: map[string]*grant{},
	}
}

// LoadConfig reads cgi.cfg.
func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path) // #nosec G304 -- the administrator names this file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseConfig(f)
}

// ParseConfig reads the text of cgi.cfg. As in Nagios, a directive it does not know is ignored.
func ParseConfig(r io.Reader) (*Config, error) {
	c := DefaultConfig()
	splunk := false
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		name, value, found := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if !found || strings.HasPrefix(name, "#") || strings.HasPrefix(name, ";") {
			continue
		}
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		on := value != "0"
		number, err := strconv.Atoi(value)
		if err != nil {
			number = 0
		}
		switch name {
		case "refresh_rate":
			c.RefreshRate = time.Duration(max(number, 0)) * time.Second
		case "result_limit":
			c.ResultLimit = max(number, 0)
		case "action_url_target":
			c.ActionURLTarget = value
		case "notes_url_target":
			c.NotesURLTarget = value
		case "physical_html_path":
			c.HTMLPath = value
		case "escape_html_tags":
			c.EscapeHTML = on
		case "ack_no_sticky":
			c.AckNotSticky = on
		case "ack_no_send":
			c.AckNotSent = on
		case "tac_cgi_hard_only":
			c.TacHardOnly = on
		case "navbar_search_addresses", "navbar_search_for_addresses":
			c.SearchAddresses = on
		case "navbar_search_aliases", "navbar_search_for_aliases":
			c.SearchAliases = on
		case "default_statusmap_layout":
			c.MapLayout = number
		case "statusmap_background_image":
			c.MapBackground = value
		case "default_statuswrl_layout":
			c.WorldLayout = number
		case "statuswrl_include":
			c.WorldInclude = value
		case "enable_splunk_integration":
			splunk = on
		case "splunk_url":
			c.SplunkURL = strings.TrimSuffix(value, "/")
		case "host_down_sound", "host_unreachable_sound", "service_critical_sound",
			"service_warning_sound", "service_unknown_sound", "normal_sound":
			c.Sounds[strings.TrimSuffix(name, "_sound")] = value
		case "use_authentication", "use_ssl_authentication", "default_user_name", "ping_syntax",
			"show_context_help", "lock_author_names":
			c.Ignored = append(c.Ignored, name)
		default:
			c.grant(name, value)
		}
	}
	if !splunk {
		c.SplunkURL = ""
	}
	return c, scanner.Err()
}

func (c *Config) grant(name, value string) {
	right, isContact := strings.CutPrefix(name, "authorized_for_")
	if !isContact {
		var isGroup bool
		if right, isGroup = strings.CutPrefix(name, "authorized_contactgroup_for_"); !isGroup {
			return
		}
	}
	g := c.grants[right]
	if g == nil {
		g = &grant{}
		c.grants[right] = g
	}
	for who := range strings.SplitSeq(value, ",") {
		if who = strings.TrimSpace(who); who == "" {
			continue
		}
		if isContact {
			g.contacts = append(g.contacts, who)
		} else {
			g.groups = append(g.groups, who)
		}
	}
}

// Rights are what a user may do besides seeing the hosts and services they are a contact of.
type Rights struct {
	AllHosts, AllServices               bool // sees all of them
	HostCommands, ServiceCommands       bool // sends commands about all of them
	SystemCommands                      bool // sends commands about the whole installation
	SystemInformation, ConfigurationSee bool
	ReadOnly                            bool // sends none
}

// Granted returns the rights that cgi.cfg gives to a user, who may be known to the configuration
// under the name of a contact.
func (c *Config) Granted(user, contact string, cat *catalog.Catalog) Rights {
	has := func(right string) bool {
		g := c.grants[right]
		return g.covers(user, cat) || g.covers(cmp.Or(contact, user), cat)
	}
	return Rights{
		AllHosts:          has("all_hosts"),
		AllServices:       has("all_services"),
		HostCommands:      has("all_host_commands"),
		ServiceCommands:   has("all_service_commands"),
		SystemCommands:    has("system_commands"),
		SystemInformation: has("system_information"),
		ConfigurationSee:  has("configuration_information"),
		ReadOnly:          has("read_only"),
	}
}
