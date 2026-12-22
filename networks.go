package main

// This file has the Networks page.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

type Network struct {
	Name     string
	ID       string `json:"Id"`
	Created  time.Time
	Driver   string
	Internal bool
	IPAM     struct {
		Config []struct{ Subnet, Gateway string }
	}
	Labels map[string]string
}

// builtIn is true for the three networks that Docker always has.
func (n *Network) builtIn() bool { return slices.Contains([]string{"bridge", "host", "none"}, n.Name) }

func loadNetworks() ([]*Network, error) {
	ids, err := docker(15*time.Second, "network", "ls", "-q", "--no-trunc")
	if err != nil || strings.TrimSpace(ids) == "" {
		return nil, err
	}
	out, err := docker(15*time.Second, append([]string{"network", "inspect"}, strings.Fields(ids)...)...)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "not found") { // one can go away between the two commands
		return nil, err
	}
	var list []*Network
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("cannot read the network list: %w", err)
	}
	slices.SortFunc(list, func(a, b *Network) int {
		if a.builtIn() != b.builtIn() {
			if b.builtIn() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return list, nil
}

// networkUsers finds the containers of a network. It also finds stopped containers.
func (m *model) networkUsers(n *Network) (list []*Container) {
	for _, c := range m.containers {
		if _, ok := c.NetworkSettings.Networks[n.Name]; ok {
			list = append(list, c)
		}
	}
	return list
}

func (c *Container) fullName() string { return strings.TrimPrefix(c.Name, "/") }

func (m *model) networkActions(key string, n *Network) []action {
	if n.Name == "host" || n.Name == "none" {
		return nil
	}
	users := m.networkUsers(n)
	var others []*Container
	for _, c := range m.containers {
		if mode := c.HostConfig.NetworkMode; !slices.Contains(users, c) && mode != "host" && mode != "none" {
			others = append(others, c)
		}
	}
	pick := func(title string, from []*Container, run func(c *Container) tea.Cmd) tea.Cmd {
		p := &picker{title: title, run: func(i int) tea.Cmd { return run(from[i]) }}
		for _, c := range from {
			p.items = append(p.items, c.fullName())
		}
		m.picker = p
		return nil
	}
	var list []action
	if len(others) > 0 {
		list = append(list, action{"a", "add a container", func() tea.Cmd {
			return pick("Add which container to "+n.Name+"?", others, func(c *Container) tea.Cmd {
				return m.dockerAction(key, "connecting", c.fullName()+" is in "+n.Name, "network", "connect", n.ID, c.ID)
			})
		}})
	}
	if len(users) > 0 {
		list = append(list, action{"d", "remove a container", func() tea.Cmd {
			return pick("Remove which container from "+n.Name+"?", users, func(c *Container) tea.Cmd {
				return m.dockerAction(key, "disconnecting", c.fullName()+" is not in "+n.Name+" now", "network", "disconnect", n.ID, c.ID)
			})
		}})
	}
	if n.builtIn() {
		return list
	}
	return append(list, action{"x", "delete", func() tea.Cmd {
		if len(users) > 0 {
			var names []string
			for _, c := range users {
				names = append(names, c.fullName())
			}
			m.alert = &confirm{title: "You cannot delete this network yet", body: "These containers use it: " + strings.Join(names, ", ") + ".\nRemove them from the network first, or delete them."}
			return nil
		}
		m.confirm = &confirm{title: "Delete the network " + n.Name + "?", yes: "Delete", danger: true,
			body: "No container uses it. No data is lost.",
			run:  func() tea.Cmd { return m.dockerAction(key, "deleting", n.Name+" is deleted", "network", "rm", n.ID) }}
		return nil
	}})
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func (m *model) askNetwork() tea.Cmd {
	f := &form{title: "New bridge network", submitText: "create"}
	f.fields = []field{
		newField("Name", "", "For example: my-app"),
		newField("Subnet", "", "Empty: Docker selects one. For example: 172.30.0.0/16"),
	}
	f.submit = func(f *form) tea.Cmd {
		name, subnet := f.value(0), f.value(1)
		if !validName.MatchString(name) {
			f.problem = "Type a name with letters, numbers, - and _"
			return nil
		}
		args := []string{"network", "create", "--driver", "bridge"}
		if subnet != "" {
			args = append(args, "--subnet="+subnet)
		}
		f.busy = true
		return func() tea.Msg {
			_, err := docker(time.Minute, append(args, name)...)
			return formDoneMsg{f, pageNetworks, "n:" + name, "The network " + name + " is ready", err}
		}
	}
	m.form = f
	return f.setFocus(0)
}

func (m *model) networkDetails(d *details, n *Network) {
	about := "Containers in this network can reach each other by name."
	more := "For example, an app can use the address db:5432 for the container db."
	switch {
	case n.Name == "bridge":
		about = "This is the default network. Containers go here if you select no network."
		more = "Containers here cannot find each other by name. Press n to make your own network for that."
	case n.Name == "host":
		about, more = "A container in this network uses the network of the Docker computer directly.", "It has no address of its own."
	case n.Name == "none":
		about, more = "A container in this network has no network connection.", ""
	case n.Driver != "bridge":
		about, more = "This network uses the driver "+n.Driver+".", ""
	}
	d.line(fg(theme.text).Render(about))
	if more != "" {
		d.line(fg(theme.dim).Render(more))
	}
	d.heading("About")
	d.pair("Type", fg(theme.text).Render(n.Driver))
	for _, c := range n.IPAM.Config {
		d.pair("Addresses", fg(theme.key).Render(c.Subnet))
		if c.Gateway != "" {
			d.pair("Gateway", fg(theme.key).Render(c.Gateway))
		}
	}
	if n.Driver == "bridge" {
		internet := "Yes"
		if n.Internal {
			internet = "No, this network is internal"
		}
		d.pair("Internet", fg(theme.text).Render(internet))
	}
	if p := n.Labels[composeLabel+"project"]; p != "" {
		d.pair("Project", fg(theme.text).Render(p))
	}
	d.pair("Made", fg(theme.text).Render(duration(time.Since(n.Created))+" ago"))

	d.heading("Containers")
	users := m.networkUsers(n)
	if len(users) == 0 {
		d.line(fg(theme.dim).Render("None"))
	}
	for _, c := range users {
		mark, markColor := statusMark(c)
		line := fg(markColor).Render(mark+" ") + fg(theme.text).Render(c.fullName())
		if ip := c.NetworkSettings.Networks[n.Name].IPAddress; ip != "" {
			line += fg(theme.dim).Render(" -> ") + fg(theme.key).Render(ip)
		} else {
			line += fg(theme.faint).Render("  no address, because it does not run")
		}
		d.line(line)
		if db := c.database(); db != nil && !n.builtIn() {
			d.line(fg(theme.dim).Render("    Other containers here use ") + fg(theme.key).Render(first(c.label("service"), c.fullName())+":"+db.port))
		}
	}
}
