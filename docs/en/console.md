# Web Console

From a figure on a wall to the line of output that explains it. Everything that is shown can be clicked, and leads to more detail.

## From the whole to the detail

The *Explorer* shows one level at a time: realms, host groups, service groups, business impacts, checks, hosts, services. Click an element to go into it, or the button in its corner to see its details without leaving the level. The path at the top of the page brings you back up, and the worst comes first.

| To see | Choose |
| --- | --- |
| Hundreds of elements at once | *Squares*: one coloured square each |
| What each of them holds | *Cards* |
| Figures to compare | *Lines* |

*What to show* keeps only what has problems, or only the problems that nobody handles. The address of the page holds all these choices: send it, and the other person sees the same thing.

## The details panel

The details of a problem, a service, a host or a group open beside the page, which stays where it was. The Escape key closes them, and the *Back* button of the browser returns to the previous ones.

For a problem, the panel tells what helps to repair it:

- **Where it comes from**: the router or the host that brings it down, the failed checks of the same host, a threshold that was passed, a command that is missing on the Poller, a configuration file changed shortly before.
- **Around the start**: what happened just before and just after, in order.
- **What suffers from it**, and **the same symptom elsewhere**.
- The output, the measures with their thresholds, and the notes and links given in the [configuration](./configuration.md#links-and-notes-for-operators).

From there you can force a check, acknowledge, or plan a downtime. *Copy the summary* gives the same facts as text, for a ticket or a chat.

These are clues drawn from states, events and configuration. They do not replace a diagnosis on the machine.

## Answer many problems at once

*Root Problems* groups the problems with the same symptom: the same check with the same kind of output. An NTP server that stops makes one line, not three hundred. Group them instead by check, host, group or realm, or list them *One by one*.

*Acknowledge them all* and *Put them all in downtime* answer the whole group. Each object still receives its own command, with its author and comment, and alerts as if it had been acknowledged alone. One action covers 5,000 problems at most: beyond that, narrow the search.

## Dashboards

The *Dashboards* page is where you, or your team, keep in sight what matters. Start from a template, or from nothing, and choose what it is about: the whole installation, a realm or a group.

| Element | Shows |
| --- | --- |
| Status | How a part of the installation is doing |
| Problems | What is wrong, grouped or one by one |
| Measures | Measures of any host or service: the last value, or a curve |
| Events | The latest problems, state changes and notifications |
| SLA Compliance | Which service levels are met, at risk or breached |
| Note | Instructions, contacts, links |

### Choose how fine

A status can be drawn in five ways, from one look to every figure: *Figures*, *Bar*, *Squares*, *Cards*, *Lines*. It lists the level you want, from realms to services, and can keep to its own part of the installation. So one dashboard can hold three figures for a wall, and the full list of one team below them.

Every figure, square or line leads to what it counts. Drag an element to move it, and its corner to resize it. The keyboard does both too.

### As text

A dashboard is also a JSON text, in the *As text* panel of the editor. Change it there, copy it to another installation, or write one with a script and the [API](./reference.md#api).

### Share it

A dashboard is private until you share it with contact groups, to look at or to edit. Only an administrator shares with everyone. Those who open it only see the hosts and services they are allowed to see.

## With a large installation

What counts and groups the whole installation is computed by the Broker, and read again every 5 seconds at most, or less often when reading takes long. Dashboards open on many screens share the same computation. After a command, its effect shows within a few seconds.
