// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/queryhandler"
)

const (
	// nerdBacklog is how many messages may wait for a subscriber. It misses those that follow.
	nerdBacklog = 256
	// longestHostPath bounds the parents that a path tells.
	longestHostPath = 64
)

var nerdChannels = []struct{ name, description string }{
	{"hostchecks", "Host check results"},
	{"servicechecks", "Service check results"},
	{"opathchecks", "Host and service checks in gource's log format"},
}

// nerd tells the results of checks to the clients that subscribed. It is a module of the Broker
// only as long as there are some.
type nerd struct {
	coming sync.Mutex // held while a client arrives or leaves
	mu     sync.Mutex // guards subs, and the channels of each
	subs   map[*queryhandler.Conn]*nerdSubscriber
}

type nerdSubscriber struct {
	channels []string
	messages chan []byte
}

func (d *Daemon) queryNerd(ctx context.Context, c *queryhandler.Conn, query string) int {
	switch query {
	case "", "help":
		return c.Reply("Manage subscriptions to NERD channels.\n" +
			"Valid commands:\n" +
			"  list                      list available channels\n" +
			"  subscribe <channel>       subscribe to a channel\n" +
			"  unsubscribe <channel>     unsubscribe to a channel\n")
	case "list":
		var out strings.Builder
		for _, ch := range nerdChannels {
			fmt.Fprintf(&out, "%-15s %s\n", ch.name, ch.description)
		}
		return c.Reply(out.String())
	}
	verb, channel, _ := strings.Cut(query, " ")
	channel, _, _ = strings.Cut(channel, ":") // a format, which Nagios does not use either
	known := false
	for _, ch := range nerdChannels {
		known = known || ch.name == channel
	}
	if !known || verb != "subscribe" && verb != "unsubscribe" {
		return queryhandler.BadRequest
	}
	if err := d.nerd.change(ctx, d, c, channel, verb == "subscribe"); err != nil {
		d.logger.Warn("cannot tell the results of checks to a client", "err", err)
		return http.StatusInternalServerError
	}
	return queryhandler.Answered
}

func (n *nerd) change(ctx context.Context, d *Daemon, c *queryhandler.Conn, channel string, wanted bool) error {
	n.coming.Lock()
	defer n.coming.Unlock()
	n.mu.Lock()
	sub, first := n.subs[c], len(n.subs) == 0
	if sub != nil {
		sub.channels = slices.DeleteFunc(sub.channels, func(ch string) bool { return ch == channel })
		if wanted {
			sub.channels = append(sub.channels, channel)
		}
	}
	n.mu.Unlock()
	if sub != nil || !wanted {
		return nil
	}
	if first {
		if err := d.registerModule(&nerdModule{nerd: n}, nil); err != nil { //nolint:contextcheck // modules live as long as the Broker
			return err
		}
	}
	sub = &nerdSubscriber{channels: []string{channel}, messages: make(chan []byte, nerdBacklog)}
	n.mu.Lock()
	if n.subs == nil {
		n.subs = make(map[*queryhandler.Conn]*nerdSubscriber)
	}
	n.subs[c] = sub
	n.mu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
			case message := <-sub.messages:
				if c.Send(message) == nil {
					continue
				}
				_ = c.Close()
			}
			n.leave(d, c)
			return
		}
	}()
	return nil
}

func (n *nerd) leave(d *Daemon, c *queryhandler.Conn) {
	n.coming.Lock()
	defer n.coming.Unlock()
	n.mu.Lock()
	delete(n.subs, c)
	none := len(n.subs) == 0
	n.mu.Unlock()
	if none {
		d.removeModule(nerdModuleName)
	}
}

func (n *nerd) publish(messages map[string][]byte) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, sub := range n.subs {
		for _, channel := range sub.channels {
			if len(messages[channel]) == 0 {
				continue
			}
			select {
			case sub.messages <- messages[channel]:
			default:
			}
		}
	}
}

const nerdModuleName = "nerd"

type nerdModule struct {
	nerd   *nerd
	broker *Daemon
	// told has the last check of each object that was told: an object also changes for other reasons.
	told  map[domain.ServiceKey]time.Time
	paths map[string]string
}

func (m *nerdModule) Name() string          { return nerdModuleName }
func (m *nerdModule) NeedsLongOutput() bool { return false }

func (m *nerdModule) setBroker(d *Daemon) { m.broker = d }

func (m *nerdModule) Init(context.Context, map[string]any) error {
	m.told, m.paths = make(map[domain.ServiceKey]time.Time), make(map[string]string)
	return nil
}

func (m *nerdModule) Close() error { return nil }

func (m *nerdModule) HandleBroks(ctx context.Context, broks []domain.Brok) error {
	messages := make(map[string][]byte)
	add := func(channel, format string, args ...any) {
		messages[channel] = fmt.Appendf(messages[channel], format, args...)
	}
	for i := range broks {
		switch broks[i].Type {
		case domain.BrokHostStatus:
			var h domain.HostStatus
			if json.Unmarshal(broks[i].Payload, &h) != nil || !m.isNews(h.Name, "", h.LastCheck) {
				continue
			}
			add("hostchecks", "%s from %d -> %d: %s\n", h.Name, known(h.LastState, domain.HostPending), known(h.State, domain.HostPending), h.Output)
			add("opathchecks", "%d|%s|M|%s/_HOST_|FFFF00\n", h.LastCheck.Unix(), cmp.Or(h.CheckSource, "(unknown engine)"), m.path(ctx, &h))
		case domain.BrokServiceStatus:
			var s domain.ServiceStatus
			if json.Unmarshal(broks[i].Payload, &s) != nil || !m.isNews(s.HostName, s.Description, s.LastCheck) {
				continue
			}
			add("servicechecks", "%s;%s from %d -> %d: %s\n", s.HostName, s.Description, known(s.LastState, domain.ServicePending), known(s.State, domain.ServicePending), s.Output)
			add("opathchecks", "%d|%s|M|%s/%s|AAAAAA\n", s.LastCheck.Unix(), cmp.Or(s.CheckSource, "(unknown engine)"), m.path(ctx, &domain.HostStatus{Name: s.HostName}), s.Description)
		default:
		}
	}
	m.nerd.publish(messages)
	return nil
}

// known replaces the state of an object never checked, which Nagios does not have, by 0.
func known[T ~int](state, pending T) int {
	if state == pending {
		return 0
	}
	return int(state)
}

func (m *nerdModule) isNews(host, service string, check *time.Time) bool {
	key := domain.ServiceKey{HostName: host, Description: service}
	if check == nil || m.told[key].Equal(*check) {
		return false
	}
	m.told[key] = *check
	return true
}

// path returns the parents of a host then its name, each one after a slash. As in Nagios, a host
// without parents is told by its name alone.
func (m *nerdModule) path(ctx context.Context, h *domain.HostStatus) string {
	if known, ok := m.paths[h.Name]; ok {
		return known
	}
	var chain []string
	for name := h.Name; name != "" && len(chain) < longestHostPath && !slices.Contains(chain, name); {
		chain = append(chain, name)
		host, err := m.broker.store.GetHost(ctx, name)
		if err != nil || len(host.Parents) == 0 {
			break
		}
		name = host.Parents[0]
	}
	out := h.Name
	if len(chain) > 1 {
		slices.Reverse(chain)
		out = "/" + strings.Join(chain, "/")
	}
	m.paths[h.Name] = out
	return out
}
