package watchdog

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// A monitor's workflow, edited on a canvas like n8n: the trigger node (the monitor's
// check) has two outputs, "up" (on success: it came back) and "down" (on failure: it
// went down). Wires lead from there to action nodes (notify, webhook, HTTP request,
// email, command, start/stop/restart, keep stopped) and flow nodes (wait, if, limit,
// repeat), one after another.

const (
	maxNodes  = 40
	maxEdges  = 80
	TriggerID = "trigger"
)

var (
	nodeIDRE = regexp.MustCompile(`^[a-z0-9_-]{1,24}$`)
	clockRE  = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	headerRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// NodeTypes lists the nodes the page offers, with their output ports.
var NodeTypes = map[string][]string{
	"trigger": {"up", "down"},
	"check":   {"passed", "failed"},
	"notify":  {"next"}, "webhook": {"next"}, "http": {"next"}, "email": {"next"}, "command": {"next"},
	"start": {"next"}, "stop": {"next"}, "restart": {"next"}, "guard": {},
	"wait": {"next"}, "if": {"true", "false"}, "limit": {"ok", "limited"}, "repeat": {"each"},
}

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Node is one box on the canvas. Only the fields of its type are used.
type Node struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Label    string  `json:"label,omitempty"` // a name of your own on the canvas
	Disabled bool    `json:"disabled,omitempty"`

	// notify, webhook, email: {{name}}-style templates
	Level   string `json:"level,omitempty"` // notify: auto, info, ok, warn, error
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
	// webhook: ntfy, discord, gotify, slack, telegram, json; http: any address
	Service string `json:"service,omitempty"`
	URL     string `json:"url,omitempty"` // webhook: holds tokens, never returned
	// http
	Method   string   `json:"method,omitempty"`
	Headers  []Header `json:"headers,omitempty"`
	Body     string   `json:"body,omitempty"`
	Status   string   `json:"status,omitempty"`
	Insecure bool     `json:"insecure,omitempty"`
	// email
	SMTPHost string `json:"smtp_host,omitempty"`
	SMTPPort int    `json:"smtp_port,omitempty"`
	Security string `json:"security,omitempty"` // starttls, tls, none
	Username string `json:"username,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	// email password, http Authorization header: never returned
	Secret    string `json:"secret,omitempty"`
	HasSecret bool   `json:"has_secret,omitempty"` // output only: a secret is saved
	Host      string `json:"host,omitempty"`       // output only: the webhook's host
	// check: any check, run as a step; continues on "passed" or "failed"
	Check *Check `json:"check,omitempty"`
	// command
	Command string `json:"command,omitempty"`
	Timeout int    `json:"timeout,omitempty"` // seconds (command, http)
	// start, stop, restart, guard
	Targets []Target `json:"targets,omitempty"`
	// wait, repeat
	Seconds int `json:"seconds,omitempty"`
	Times   int `json:"times,omitempty"` // repeat: at most this often, 0 = while the state lasts
	// if: state (still in this state), duration (for at least Minutes), time (From-To),
	// weekday (Days, 0 = Sunday), previous (the step before succeeded)
	Cond     string `json:"cond,omitempty"`
	Minutes  int    `json:"minutes,omitempty"`
	TimeFrom string `json:"from_time,omitempty"`
	TimeTo   string `json:"to_time,omitempty"`
	Days     []int  `json:"days,omitempty"`
	// limit: at most Count passes per Per minutes
	Count int `json:"count,omitempty"`
	Per   int `json:"per,omitempty"`
}

type Edge struct {
	From string `json:"from"`
	Port string `json:"port"`
	To   string `json:"to"`
}

type Flow struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

func (f Flow) node(id string) (Node, bool) {
	for _, n := range f.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// next lists the nodes wired to a node's port, top to bottom as drawn.
func (f Flow) next(id, port string) []Node {
	var out []Node
	for _, e := range f.Edges {
		if e.From == id && e.Port == port {
			if n, ok := f.node(e.To); ok {
				out = append(out, n)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Y < out[j].Y })
	return out
}

// Guards are the targets of enabled "keep stopped" nodes (wired to the failure output).
func (f Flow) Guards() []Target {
	var out []Target
	for _, n := range f.Nodes {
		if n.Type == "guard" && !n.Disabled {
			out = append(out, n.Targets...)
		}
	}
	return out
}

// DefaultFlow is a new monitor's: the bell on failure and on success.
func DefaultFlow() Flow {
	return Flow{Nodes: []Node{{ID: TriggerID, Type: "trigger", X: 80, Y: 200},
		{ID: "n1", Type: "notify", X: 420, Y: 80, Level: "auto"}, {ID: "n2", Type: "notify", X: 420, Y: 320, Level: "auto"}},
		Edges: []Edge{{TriggerID, "up", "n1"}, {TriggerID, "down", "n2"}}}
}

func (n *Node) defaults() {
	switch n.Type {
	case "notify":
		if n.Level == "" {
			n.Level = "auto"
		}
	case "http":
		if n.Method == "" {
			n.Method = "POST"
		}
		if n.Status == "" {
			n.Status = "200-299"
		}
		if n.Timeout == 0 {
			n.Timeout = 15
		}
	case "email":
		if n.Security == "" {
			n.Security = "starttls"
		}
		if n.SMTPPort == 0 {
			n.SMTPPort = map[string]int{"tls": 465, "starttls": 587, "none": 25}[n.Security]
		}
	case "command":
		if n.Timeout == 0 {
			n.Timeout = 30
		}
	case "check":
		if n.Timeout == 0 {
			n.Timeout = 10
		}
		if n.Check != nil {
			c := *n.Check
			mon := Monitor{Check: c}
			mon.Defaults() // the check's own defaults (HTTP method, status codes…)
			n.Check = &mon.Check
		}
	case "limit":
		if n.Per == 0 {
			n.Per = 60
		}
	}
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && safeText(s, 1024)
}

func (n Node) validate() error {
	what := n.ID
	if n.Label != "" {
		what = n.Label
	}
	bad := func(msg string) error { return fmt.Errorf("%s: %s", what, msg) }
	if !safeText(n.Label, 60) || n.X < -20000 || n.X > 20000 || n.Y < -20000 || n.Y > 20000 {
		return bad("invalid name or position")
	}
	if !safeText(n.Title, 200) || len(n.Message) > 2000 || strings.ContainsRune(n.Message, 0) {
		return bad("the title may have 200 characters, the message 2000")
	}
	switch n.Type {
	case "trigger":
	case "check":
		if n.Check == nil || n.Check.Kind == "" {
			return bad("choose what to check")
		}
		if n.Check.Mount {
			return bad("a check step never mounts a share (only the trigger can)")
		}
		if n.Timeout < 1 || n.Timeout > 60 {
			return bad("the time limit is 1-60 seconds")
		}
		if err := n.Check.validate(); err != nil {
			return bad(err.Error())
		}
	case "notify":
		if !map[string]bool{"auto": true, "info": true, "ok": true, "warn": true, "error": true}[n.Level] {
			return bad("unknown level")
		}
	case "webhook":
		if !map[string]bool{"ntfy": true, "discord": true, "gotify": true, "slack": true, "telegram": true, "json": true}[n.Service] {
			return bad("choose a service")
		}
		if !validURL(n.URL) {
			return bad("enter the webhook as an http(s) address without a user name or password in it")
		}
	case "http":
		if !map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true}[n.Method] {
			return bad("unknown method")
		}
		if !validURL(n.URL) {
			return bad("enter an http(s) address without a user name or password in it")
		}
		if len(n.Headers) > 10 {
			return bad("at most 10 headers")
		}
		for _, h := range n.Headers {
			if !headerRE.MatchString(h.Name) || !safeText(h.Value, 500) || strings.EqualFold(h.Name, "Authorization") || strings.EqualFold(h.Name, "Host") {
				return bad("invalid header (put an Authorization value in the secret field)")
			}
		}
		if len(n.Body) > 8000 || !statusRE.MatchString(n.Status) || n.Timeout < 1 || n.Timeout > 60 || !safeText(n.Secret, 1000) {
			return bad("the body may have 8000 characters, accepted status codes look like 200-299 and the timeout is 1-60 seconds")
		}
	case "email":
		if !hostRE.MatchString(n.SMTPHost) || n.SMTPPort < 1 || n.SMTPPort > 65535 || !map[string]bool{"starttls": true, "tls": true, "none": true}[n.Security] {
			return bad("enter the SMTP server, port and security")
		}
		if !safeText(n.Username, 200) || !safeText(n.Secret, 500) || (n.Username != "" && n.Secret == "") {
			return bad("a user name needs a password")
		}
		if a, err := mail.ParseAddress(n.From); err != nil || !safeText(n.From, 200) || a.Address == "" {
			return bad("enter the sender address")
		}
		to, err := mail.ParseAddressList(n.To)
		if err != nil || len(to) == 0 || len(to) > 10 || !safeText(n.To, 1000) {
			return bad("enter 1 to 10 recipient addresses, separated by commas")
		}
	case "command":
		if strings.TrimSpace(n.Command) == "" || len(n.Command) > 2000 || strings.ContainsRune(n.Command, 0) || n.Timeout < 1 || n.Timeout > 600 {
			return bad("enter a command (up to 2000 characters) and a timeout of 1-600 seconds")
		}
	case "start", "stop", "restart", "guard":
		if len(n.Targets) == 0 || len(n.Targets) > maxTargets {
			return bad(fmt.Sprintf("choose 1 to %d apps", maxTargets))
		}
		seen := map[string]bool{}
		for _, t := range n.Targets {
			if err := validTarget(t, n.Type == "guard"); err != nil {
				return bad(err.Error())
			}
			if seen[t.Key()] {
				return bad(t.Label() + " is listed twice")
			}
			seen[t.Key()] = true
		}
	case "wait":
		if n.Seconds < 1 || n.Seconds > 86400 {
			return bad("wait 1 second to 24 hours")
		}
	case "repeat":
		if n.Seconds < 10 || n.Seconds > 86400 || n.Times < 0 || n.Times > 1000 {
			return bad("repeat every 10 seconds to 24 hours, at most 1000 times (0 = as long as the state lasts)")
		}
	case "if":
		switch n.Cond {
		case "state", "previous":
		case "duration":
			if n.Minutes < 1 || n.Minutes > 10080 {
				return bad("1 minute to 7 days")
			}
		case "time":
			if !clockRE.MatchString(n.TimeFrom) || !clockRE.MatchString(n.TimeTo) || n.TimeFrom == n.TimeTo {
				return bad("enter a time range like 08:00 to 22:00")
			}
		case "weekday":
			if len(n.Days) == 0 || len(n.Days) > 7 {
				return bad("choose days")
			}
			for _, d := range n.Days {
				if d < 0 || d > 6 {
					return bad("invalid day")
				}
			}
		default:
			return bad("choose a condition")
		}
	case "limit":
		if n.Count < 1 || n.Count > 100 || n.Per < 1 || n.Per > 10080 {
			return bad("allow 1 to 100 times per 1 minute to 7 days")
		}
	default:
		return bad("unknown node type")
	}
	return nil
}

// validate checks the whole workflow: nodes, wires on existing ports, no loops, guards
// wired straight to the failure output and not also started, stopped or restarted.
func (f Flow) validate() error {
	if len(f.Nodes) > maxNodes || len(f.Edges) > maxEdges {
		return fmt.Errorf("At most %d nodes and %d wires.", maxNodes, maxEdges)
	}
	ids := map[string]Node{}
	for _, n := range f.Nodes {
		if !nodeIDRE.MatchString(n.ID) {
			return errors.New("Invalid node ID.")
		}
		if _, dup := ids[n.ID]; dup {
			return errors.New("Two nodes have the ID " + n.ID + ".")
		}
		if (n.ID == TriggerID) != (n.Type == "trigger") {
			return errors.New("The workflow needs exactly one trigger.")
		}
		if err := n.validate(); err != nil {
			return err
		}
		ids[n.ID] = n
	}
	if _, ok := ids[TriggerID]; !ok {
		return errors.New("The workflow needs its trigger.")
	}
	seen, in := map[Edge]bool{}, map[string][]Edge{}
	for _, e := range f.Edges {
		from, ok1 := ids[e.From]
		_, ok2 := ids[e.To]
		if !ok1 || !ok2 || e.To == TriggerID || e.From == e.To {
			return errors.New("A wire connects nodes that do not exist.")
		}
		okPort := false
		for _, p := range NodeTypes[from.Type] {
			okPort = okPort || p == e.Port
		}
		if !okPort || seen[e] {
			return errors.New("A wire starts at an output that does not exist, or is drawn twice.")
		}
		seen[e] = true
		in[e.To] = append(in[e.To], e)
	}
	// No loops: repeat nodes do the repeating.
	color := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		color[id] = 1
		for _, e := range f.Edges {
			if e.From != id {
				continue
			}
			if color[e.To] == 1 || (color[e.To] == 0 && !visit(e.To)) {
				return false
			}
		}
		color[id] = 2
		return true
	}
	if !visit(TriggerID) {
		return errors.New("Wires may not go in a circle; use a Repeat node instead.")
	}
	for id := range ids {
		if color[id] == 0 && !visit(id) {
			return errors.New("Wires may not go in a circle; use a Repeat node instead.")
		}
	}
	guarded, acted := map[string]bool{}, map[string]string{}
	for _, n := range f.Nodes {
		switch n.Type {
		case "guard":
			for _, e := range in[n.ID] {
				if e.From != TriggerID || e.Port != "down" {
					return errors.New("Wire “Keep stopped” nodes straight to the trigger's failure output.")
				}
			}
			if len(in[n.ID]) == 0 && !n.Disabled {
				return errors.New("Wire the “Keep stopped” node to the trigger's failure output, or turn it off.")
			}
			for _, t := range n.Targets {
				guarded[t.Key()] = true
			}
		case "start", "stop", "restart":
			for _, t := range n.Targets {
				acted[t.Key()] = t.Label()
			}
		}
	}
	for k, label := range acted {
		if guarded[k] {
			return errors.New(label + " is kept stopped by this monitor, so it cannot also be started, stopped or restarted here.")
		}
	}
	return nil
}

// fromLegacy builds the workflow of a monitor saved by the previous Watchdog version, so
// it behaves the same: the bell and the webhook on changes, the guard, and restarts
// (right away, then again while it stays down, up to the limit per hour, then one
// "restarts did not help" message).
func fromLegacy(notify bool, hook Webhook, guard, restart []Target, limit, interval, failAfter int) Flow {
	f := Flow{Nodes: []Node{{ID: TriggerID, Type: "trigger", X: 80, Y: 220}}}
	id := 0
	add := func(n Node, from, port string) string {
		id++
		n.ID = fmt.Sprintf("n%d", id)
		f.Nodes = append(f.Nodes, n)
		f.Edges = append(f.Edges, Edge{from, port, n.ID})
		return n.ID
	}
	upY, downY := 40.0, 300.0
	for _, branch := range []string{"up", "down"} {
		y := &upY
		if branch == "down" {
			y = &downY
		}
		if notify {
			add(Node{Type: "notify", Level: "auto", X: 420, Y: *y}, TriggerID, branch)
			*y += 130
		}
		if hook.Kind != "" && hook.URL != "" {
			add(Node{Type: "webhook", Service: hook.Kind, URL: hook.URL, X: 420, Y: *y}, TriggerID, branch)
			*y += 130
		}
	}
	if len(guard) > 0 {
		add(Node{Type: "guard", Targets: guard, X: 420, Y: downY}, TriggerID, "down")
		downY += 130
	}
	if len(restart) > 0 {
		rep := add(Node{Type: "repeat", Seconds: max(60, interval*failAfter), X: 420, Y: downY}, TriggerID, "down")
		lim := add(Node{Type: "limit", Count: max(1, limit), Per: 60, X: 740, Y: downY}, rep, "each")
		add(Node{Type: "restart", Targets: restart, X: 1060, Y: downY}, lim, "ok")
		msg := fmt.Sprintf("Gave up: restarted %d times in the last hour and it is still down", max(1, limit))
		if notify {
			add(Node{Type: "notify", Level: "error", Title: "{{name}}: restarts did not help", Message: msg, X: 1060, Y: downY + 150}, lim, "limited")
		}
		if hook.Kind != "" && hook.URL != "" {
			add(Node{Type: "webhook", Service: hook.Kind, URL: hook.URL, Title: "{{name}}: restarts did not help", Message: msg, X: 1060, Y: downY + 280}, lim, "limited")
		}
	}
	return f
}
