package main

// The UI is a stack of screens, and a screen is either a table or scrollable text.

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

var windows = []time.Duration{15 * time.Minute, time.Hour, 3 * time.Hour, 12 * time.Hour, 24 * time.Hour, 72 * time.Hour, 168 * time.Hour}

var regions = []string{
	"us-east-1", "us-east-2", "us-west-1", "us-west-2", "ca-central-1", "ca-west-1", "mx-central-1", "sa-east-1",
	"eu-west-1", "eu-west-2", "eu-west-3", "eu-central-1", "eu-central-2", "eu-north-1", "eu-south-1", "eu-south-2",
	"ap-south-1", "ap-south-2", "ap-northeast-1", "ap-northeast-2", "ap-northeast-3", "ap-southeast-1", "ap-southeast-2",
	"ap-southeast-3", "ap-southeast-4", "ap-southeast-5", "ap-southeast-7", "ap-east-1", "ap-east-2",
	"af-south-1", "me-south-1", "me-central-1", "il-central-1",
}

type result struct {
	table  table
	text   string
	charts []chart
	facts  [][2]string
}

type screen struct {
	title    string
	kind     string // "home", "types", "list", "profiles", "regions", "actions", "confirm" or "text"
	service  string // service ID when kind == "list"
	load     func(context.Context, aws.Config, time.Duration) (result, error)
	windowed bool // reloads when the time window changes
	tail     bool // start scrolled to the bottom
	once     bool // load changes things: never run it twice
	stale    bool // something changed; reload when shown again

	item    *row     // the resource a detail, log or action screen is about
	acts    []action // the "actions" menu
	pending *pending // the "confirm" screen

	table   table
	text    string
	err     error
	loading bool
	seq     int
	cursor  int
	filter  string
	sortBy  int    // column+1, 0 = as loaded
	want    string // resource ID to select once loaded
	facts   [][2]string
	tabs    *tabset
	window  int                          // the time window it was loaded with
	keep    bool                         // a form: never reload over what was typed
	pattern string                       // CloudWatch search on a log screen
	marks   map[string]bool              // rows picked with space
	submit  func(*model, string) tea.Cmd // the "input" box
	add     keyFunc                      // "n" on a panel
	build   func() table                 // panels made from saved settings
	charts  []chart

	cacheKey string // wrapped and coloured text
	cache    []string
}

type loadedMsg struct {
	s   *screen
	seq int
	result
	err error
}

// pending is an action waiting for input or confirmation.
type pending struct {
	a               action
	item            row
	original, input string
}

// templateMsg carries the fetched editor text; editedMsg what came back.
type templateMsg struct {
	p      pending
	origin *screen
	err    error
}

type editedMsg struct {
	p      pending
	origin *screen
	err    error
}

type cliDoneMsg struct{ err error }

type accountMsg struct{ gen, account string }

type loginMsg struct{ err error }

type model struct {
	set        *Settings
	loadConfig func(context.Context, string, string) (aws.Config, error)
	stack      []*screen
	w, h       int
	window     int // index into windows
	filtering  bool
	account    string
	status     string
	cmdline    *string // the ":" line while it is open
	cmdID      string  // $ID for it
	frame      int     // spinner
	histAt     int     // how far up the ":" history
	watch      bool    // reload every few seconds
	watchGen   int
}

func newModel(set *Settings) *model {
	m := &model{set: set, loadConfig: loadAWS, w: 100, h: 30, window: 1}
	m.stack = []*screen{{title: "Services", kind: "home"}}
	for i, w := range windows {
		if short(w) == set.Range {
			m.window = i
		}
	}
	m.buildHome()
	return m
}

func loadAWS(ctx context.Context, profile, region string) (aws.Config, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if profile != "" {
		opts = append(opts, awsconfig.WithSharedConfigProfile(profile))
	}
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err == nil && cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return cfg, err
}

func (m *model) Init() tea.Cmd {
	return m.whoami()
}

func (m *model) top() *screen { return m.stack[len(m.stack)-1] }

func (m *model) whoami() tea.Cmd {
	profile, region, load := m.set.Profile, m.set.Region, m.loadConfig
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		msg := accountMsg{gen: profile + "/" + region, account: "not signed in"}
		if cfg, err := load(ctx, profile, region); err == nil {
			if out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err == nil {
				msg.account = aws.ToString(out.Account) + " " + cfg.Region
			}
		}
		return msg
	}
}

// fetch (re)loads a screen in the background.
func (m *model) fetch(s *screen) tea.Cmd {
	if s.load == nil {
		return nil
	}
	s.seq++
	s.window = m.window
	s.loading, s.err = true, nil
	seq, profile, region, window, load := s.seq, m.set.Profile, m.set.Region, windows[m.window], m.loadConfig
	do, timeout := s.load, 2*time.Minute
	if s.once {
		s.load, timeout = nil, 30*time.Minute // uploads and deletes can be slow
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), profileKey{}, profile), timeout)
		defer cancel()
		msg := loadedMsg{s: s, seq: seq}
		cfg, err := load(ctx, profile, region)
		if err == nil {
			msg.result, err = do(ctx, cfg, window)
		}
		msg.err = err
		return msg
	}
}

func (m *model) push(s *screen) tea.Cmd {
	m.filtering = false
	m.stack = append(m.stack, s)
	return m.fetch(s)
}

func (m *model) pop() tea.Cmd {
	if len(m.stack) > 1 {
		m.stack = m.stack[:len(m.stack)-1]
	}
	s := m.top()
	if s.kind == "home" {
		m.buildHome()
	}
	if s.build != nil {
		s.table = s.build()
	}
	if s.stale {
		s.stale = false
		return m.fetch(s)
	}
	return nil
}

func (m *model) save() {
	if err := m.set.save(); err != nil {
		m.status = "could not save settings: " + err.Error()
	}
}

const (
	recentGroup = "Recent"
	pinGroup    = "Pinned resources"
	cmdGroup    = "Commands" // only listed while searching
)

var homeCommands = []struct{ verb, name, words string }{
	{"profile", "Switch profile", "account"},
	{"region", "Switch region", "change"},
	{"login", "Sign in", "sso login credentials keys"},
	{"help", "Help", "keys shortcuts"},
	{"quit", "Quit", "exit"},
}

func (m *model) buildHome() {
	h := m.top()
	var was row
	if h.filter == "" && h.cursor < len(h.table.rows) {
		was = h.table.rows[h.cursor]
	}
	known := []string{"types"}
	for _, c := range categories {
		known = append(known, c.ids...)
	}
	t := table{cols: []string{"Service", "ID"}}
	add := func(group string, ids ...string) {
		for _, id := range ids {
			name, words := "All resource types…", "other"
			if id != "types" {
				s, ok := serviceByID(id)
				if !ok {
					continue
				}
				name, words = s.name, group
				for _, a := range serviceActions(id) {
					words += " " + a.name
				}
			}
			t.rows = append(t.rows, row{id: id, group: group, cells: []string{name, id, words}})
		}
	}
	add(favGroup, m.set.Favorites...)
	for _, key := range m.set.Pinned {
		svc, res, _ := strings.Cut(key, "|")
		if s, ok := serviceByID(svc); ok {
			t.rows = append(t.rows, row{id: "pin:" + key, group: pinGroup, cells: []string{res, s.name, "pinned " + s.name}})
		}
	}
	add(recentGroup, slices.DeleteFunc(slices.Clone(m.set.Recent), func(id string) bool { return slices.Contains(m.set.Favorites, id) })...)
	for i, c := range categories {
		var ids []string
		if i == 0 {
			for _, s := range builtins {
				if !slices.Contains(known, s.id) {
					ids = append(ids, s.id)
				}
			}
		}
		ids = append(ids, c.ids...)
		add(c.name, slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(m.set.Favorites, id) })...)
	}
	for _, c := range homeCommands {
		t.rows = append(t.rows, row{id: "cmd:" + c.verb, group: cmdGroup, cells: []string{c.name, c.verb, c.words}})
	}
	h.table = t
	// Stay on the same item when rows above it come and go.
	if i := slices.IndexFunc(t.rows, func(r row) bool { return r.id == was.id && r.group == was.group }); i >= 0 {
		h.cursor = i
	}
}

// searchHome is what typing on the home page finds, best match first.
func searchHome(rows []row, query string) []row {
	q := strings.ToLower(strings.TrimSpace(query))
	var ranked [4][]row
	for _, r := range rows {
		if q == "" {
			if r.group != cmdGroup {
				ranked[0] = append(ranked[0], r)
			}
			continue
		}
		if r.group == recentGroup {
			continue // already listed under its own section
		}
		names := []string{strings.ToLower(r.cells[0]), strings.ToLower(r.id)}
		for a, target := range aliases {
			if target == r.id {
				names = append(names, a)
			}
		}
		all := strings.ToLower(strings.Join(names, " ") + " " + r.cells[2])
		has := func(match func(string, string) bool) bool {
			return slices.ContainsFunc(names, func(n string) bool { return match(n, q) })
		}
		switch {
		case slices.Contains(names, q):
			ranked[0] = append(ranked[0], r)
		case has(strings.HasPrefix):
			ranked[1] = append(ranked[1], r)
		case has(strings.Contains):
			ranked[2] = append(ranked[2], r)
		case !slices.ContainsFunc(strings.Fields(q), func(w string) bool { return !strings.Contains(all, w) }):
			ranked[3] = append(ranked[3], r)
		}
	}
	out := slices.Concat(ranked[0], ranked[1], ranked[2], ranked[3])
	// Offer to look inside the services too. Several words with no match stay a
	// command line.
	if len(q) >= 2 && (len(out) > 0 || !strings.Contains(q, " ")) {
		out = append(out, row{id: "cmd:find " + q, group: cmdGroup, cells: []string{"Search every service for “" + q + "”", "find", ""}})
	}
	return out
}

// openHome opens whatever a home row stands for.
func (m *model) openHome(r row) tea.Cmd {
	if verb, ok := strings.CutPrefix(r.id, "cmd:"); ok {
		return m.runLine(verb)
	}
	id, want := r.id, ""
	if key, ok := strings.CutPrefix(id, "pin:"); ok {
		id, want, _ = strings.Cut(key, "|")
	}
	if id == "types" {
		return m.openTypes()
	}
	svc, ok := serviceByID(id)
	if !ok {
		return nil
	}
	open := m.openService
	if strings.HasPrefix(id, "child:") {
		open = m.pushList // not a "recent service"
	}
	cmd := open(svc)
	m.top().want = want
	return cmd
}

// resetHome goes back to the unsearched home page.
func (m *model) resetHome() {
	m.stack, m.filtering = m.stack[:1], false
	if m.stack[0].filter != "" {
		m.stack[0].filter, m.stack[0].cursor = "", 0
	}
	m.buildHome()
}

func (m *model) openService(s service) tea.Cmd {
	m.set.Recent = slices.DeleteFunc(m.set.Recent, func(id string) bool { return id == s.id })
	m.set.Recent = slices.Insert(m.set.Recent, 0, s.id)
	m.set.Recent = m.set.Recent[:min(len(m.set.Recent), 5)]
	m.save()
	return m.pushList(s)
}

// pushList shows a list without remembering it as the place to start.
func (m *model) pushList(s service) tea.Cmd {
	return m.push(&screen{title: s.name, kind: "list", service: s.id, sortBy: m.set.Sort[s.id],
		load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
			t, err := s.list(ctx, cfg)
			return result{table: t}, err
		}})
}

func (m *model) openTypes() tea.Cmd {
	return m.push(&screen{title: "All resource types", kind: "types",
		load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
			names, err := listTypes(ctx, cfg)
			t := table{cols: []string{"Type"}}
			for _, n := range names {
				t.rows = append(t.rows, row{id: n, cells: []string{n}})
			}
			return result{table: t}, err
		}})
}

func (m *model) openPicker(kind string) tea.Cmd {
	title, cur, values := "Profiles", m.set.Profile, listProfiles()
	if kind == "regions" {
		title, cur, values = "Regions", m.set.Region, regions
	}
	s := &screen{title: title, kind: kind, table: table{cols: []string{"  Name"}}}
	for i, v := range append([]string{""}, values...) {
		label, mark := v, "  "
		if v == "" {
			label = "(default from environment / profile)"
		}
		if v == cur {
			mark, s.cursor = "● ", i
		}
		s.table.rows = append(s.table.rows, row{id: v, cells: []string{mark + label}})
	}
	return m.push(s)
}

// pickRegion switches region and remembers it for this profile.
func (m *model) pickRegion(region string) tea.Cmd {
	if m.set.Regions == nil {
		m.set.Regions = map[string]string{}
	}
	m.set.Regions[m.set.Profile] = region
	return m.switchTo(m.set.Profile, region)
}

// switchTo applies a new profile or region and reloads the service being viewed.
func (m *model) switchTo(profile, region string) tea.Cmd {
	m.set.Profile, m.set.Region = profile, region
	m.save()
	m.account = ""
	current := ""
	for _, s := range m.stack {
		// A list inside an item belongs to the old account; keep its parent.
		if _, ok := serviceByID(s.service); ok && s.kind == "list" && !strings.HasPrefix(s.service, "child:") {
			current = s.service
		}
	}
	m.resetHome()
	cmds := []tea.Cmd{m.whoami()}
	if s, ok := serviceByID(current); ok {
		cmds = append(cmds, m.openService(s))
	}
	return tea.Batch(cmds...)
}

func (m *model) pinKey(s *screen, r row) string { return s.service + "|" + r.id }

func (m *model) visible() []row { return m.rowsOf(m.top()) }

// rowsOf is a screen's filtered, sorted rows with pinned resources first.
func (m *model) rowsOf(s *screen) []row {
	var pinned, rest []row
	if s.kind == "home" {
		return searchHome(s.table.rows, s.filter)
	}
	f := strings.ToLower(s.filter)
	if s.kind == "confirm" {
		f = "" // the filter holds the typed confirmation there
	}
	for _, r := range s.table.rows {
		if !strings.Contains(strings.ToLower(strings.Join(r.cells, " ")), f) {
			continue
		}
		if s.kind == "list" && slices.Contains(m.set.Pinned, m.pinKey(s, r)) {
			pinned = append(pinned, r)
		} else {
			rest = append(rest, r)
		}
	}
	if col := s.sortBy - 1; col >= 0 {
		slices.SortStableFunc(rest, func(a, b row) int {
			if col >= len(a.cells) || col >= len(b.cells) {
				return 0 // a saved sort for a column that no longer exists
			}
			return natural(a.cells[col], b.cells[col])
		})
	}
	return append(pinned, rest...)
}

var units = map[string]float64{" B": 1, " KB": 1 << 10, " MB": 1 << 20, " GB": 1 << 30, " TB": 1 << 40}

func number(s string) (float64, bool) {
	scale := 1.0
	for u, n := range units {
		if v, ok := strings.CutSuffix(s, u); ok {
			s, scale = v, n
		}
	}
	x, err := strconv.ParseFloat(strings.TrimRight(s, "sd"), 64)
	return x * scale, err == nil
}

// natural compares numbers as numbers ("9" before "128") and text without case.
func natural(a, b string) int {
	x, okA := number(a)
	y, okB := number(b)
	if okA && okB {
		return cmp.Compare(x, y)
	}
	return cmp.Compare(strings.ToLower(a), strings.ToLower(b))
}

func (m *model) move(n int) {
	s := m.top()
	last := len(m.visible()) - 1
	if s.kind == "text" {
		// For text the cursor is the first line on screen.
		last = len(m.textLines(s)) - m.bodyHeight()
	}
	s.cursor = max(0, min(s.cursor+n, last))
}

func (m *model) selected() (row, bool) {
	rows := m.visible()
	s := m.top()
	if (s.kind == "text" || s.kind == "resource") && s.item != nil {
		return *s.item, true
	}
	if s.kind == "text" || s.kind == "confirm" || s.loading || s.cursor >= len(rows) {
		return row{}, false
	}
	return rows[s.cursor], true
}

func (m *model) enter() tea.Cmd {
	s := m.top()
	if s.kind == "resource" || s.kind == "panel" || s.kind == "choice" {
		rows := m.visible()
		if s.loading && len(rows) == 0 || s.cursor >= len(rows) || rows[s.cursor].open == nil {
			return nil
		}
		if s.kind == "choice" {
			m.pop()
		}
		return rows[s.cursor].open(m)
	}
	r, ok := m.selected()
	if s.kind == "home" && s.filter != "" {
		line := strings.TrimSpace(s.filter)
		// No match but several words: treat it like a ":" line.
		if !ok && !strings.Contains(line, " ") {
			return nil
		}
		s.filter, s.cursor = "", 0
		if !ok {
			return m.runLine(line)
		}
		if i := slices.IndexFunc(m.visible(), func(v row) bool { return v.id == r.id }); i >= 0 {
			s.cursor = i
		}
	}
	if !ok {
		return nil
	}
	switch s.kind {
	case "actions":
		a, item := s.acts[slices.IndexFunc(s.acts, func(a action) bool { return a.name == r.id })], *s.item
		m.pop()
		return m.start(a, item)
	case "home":
		return m.openHome(r)
	case "types":
		if svc, ok := serviceByID(r.id); ok {
			return m.openService(svc)
		}
	case "profiles":
		return m.switchTo(r.id, m.set.Regions[r.id])
	case "regions":
		return m.pickRegion(r.id)
	case "list":
		if r.child != nil && !strings.HasPrefix(r.child.id, "child:cost:") {
			return m.pushList(*r.child)
		}
		if r.child != nil {
			return m.pushList(*r.child)
		}
		return m.openResource(r)
	}
	return nil
}

// details opens the resource page, also for rows that enter drills into.
func (m *model) details() tea.Cmd {
	r, ok := m.selected()
	if !ok || m.top().kind != "list" {
		return nil
	}
	return m.openResource(r)
}

// rowKey runs what e or x does on the selected panel row.
func (m *model) rowKey(key string) tea.Cmd {
	s, rows := m.top(), m.visible()
	if s.kind != "panel" || s.loading || s.cursor >= len(rows) {
		return nil
	}
	f := rows[s.cursor].edit
	if key == "x" {
		f = rows[s.cursor].remove
	}
	if f == nil {
		m.status = "nothing to " + map[string]string{"e": "edit", "x": "remove"}[key] + " here"
		return nil
	}
	return f(m)
}

func (m *model) favorite() {
	s := m.top()
	r, ok := m.selected()
	if !ok {
		return
	}
	switch {
	case strings.HasPrefix(r.id, "cmd:"):
		return
	case strings.HasPrefix(r.id, "pin:"):
		m.set.Pinned = toggle(m.set.Pinned, strings.TrimPrefix(r.id, "pin:"))
	case s.kind == "list":
		m.set.Pinned = toggle(m.set.Pinned, m.pinKey(s, r))
	case (s.kind == "home" || s.kind == "types") && r.id != "types":
		m.set.Favorites = toggle(m.set.Favorites, r.id)
	default:
		return
	}
	m.save()
	if s.kind == "home" {
		m.buildHome()
	}
}

func (m *model) openLogs() tea.Cmd {
	if i := m.tabNamed("Logs"); i >= 0 {
		return m.switchTab(i)
	}
	r, ok := m.selected()
	if !ok || r.logs == "" {
		m.status = "no logs for this item"
		return nil
	}
	return m.logsScreen(r)
}

func (m *model) openMetrics() tea.Cmd {
	if i := m.tabNamed("Metrics"); i >= 0 {
		return m.switchTab(i)
	}
	r, ok := m.selected()
	if !ok || r.metrics == nil {
		m.status = "no metrics for this item"
		return nil
	}
	return m.metricsScreen(r)
}

func (m *model) login() tea.Cmd {
	args, why := signIn(m.set.Profile)
	if args == nil {
		m.status = why
		return nil
	}
	return tea.ExecProcess(exec.Command("aws", args...), func(err error) tea.Msg { return loginMsg{err} })
}

func (m *model) openActions() tea.Cmd {
	r, ok := m.selected()
	acts := actionsFor(r)
	if items := m.marked(m.top()); len(items) > 0 && m.top().kind == "list" {
		acts, r = bulk(items), row{id: fmt.Sprintf("%d items", len(items)), typ: items[0].typ}
		ok = true
	}
	if !ok || len(acts) == 0 {
		m.status = "no actions for this item (try : for any aws command)"
		return nil
	}
	s := &screen{title: r.id, kind: "actions", item: &r, acts: acts, table: table{cols: []string{"Action"}}}
	for _, a := range acts {
		s.table.rows = append(s.table.rows, row{id: a.name, cells: []string{a.name}})
	}
	return m.push(s)
}

// env resolves the current config and the environment for a CLI call.
func (m *model) env(ctx context.Context, id string) ([]string, error) {
	cfg, err := m.loadConfig(ctx, m.set.Profile, m.set.Region)
	return cliEnv(os.Environ(), m.set.Profile, cfg.Region, id), err
}

// missingValue names the one value a prompt action still needs, or "" when the
// command takes more than one (those are completed on the ":" line).
func missingValue(args []string) string {
	last := args[len(args)-1]
	switch {
	case strings.HasPrefix(last, "--"):
		return strings.TrimPrefix(last, "--")
	case strings.HasSuffix(last, "="):
		return strings.TrimSuffix(last[strings.LastIndex(last, ",")+1:], "=")
	}
	return ""
}

// filled is a prompt action with its value supplied, ready to confirm.
func (a action) filled(v string) action {
	args := slices.Clone(a.args)
	if i := len(args) - 1; strings.HasSuffix(args[i], "=") {
		args[i] += v
	} else {
		args = append(args, v)
	}
	a.args, a.prompt = args, false
	return a
}

// start takes an action as far as it can without the user.
func (m *model) start(a action, item row) tea.Cmd {
	p, origin := pending{a: a, item: item}, m.top()
	switch {
	case a.form != nil:
		return a.form(m)
	case a.prompt && missingValue(a.args) != "":
		return m.ask(a.name+" — "+missingValue(a.args), "", func(m *model, v string) tea.Cmd {
			if v == "" {
				return nil
			}
			return m.confirm(pending{a: a.filled(v), item: item})
		})
	case a.prompt:
		words := []string{}
		for _, w := range expand(a.args, item.id, "") {
			words = append(words, quote(w))
		}
		line := strings.Join(words, " ")
		if !strings.HasSuffix(line, "/") && !strings.HasSuffix(line, "=") && !strings.HasSuffix(line, "='") {
			line += " "
		}
		m.cmdline, m.cmdID, m.histAt = &line, item.id, 0
	case a.interactive:
		env, err := m.env(context.Background(), item.id)
		if err != nil {
			m.status = err.Error()
			return nil
		}
		cmd := onTerminal(env, `aws "$@"`, expand(a.args, item.id, "")...)
		return tea.ExecProcess(cmd, func(err error) tea.Msg { return cliDoneMsg{err} })
	case a.template != nil:
		m.status = a.name + ": fetching…"
		profile, region, load := m.set.Profile, m.set.Region, m.loadConfig
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			cfg, err := load(ctx, profile, region)
			if err == nil {
				p.original, err = a.template(ctx, cfg)
			}
			p.input = p.original
			return templateMsg{p, origin, err}
		}
	case a.input != "":
		p.input = a.input
		return m.edit(p, origin)
	default:
		return m.confirm(p)
	}
	return nil
}

func (m *model) edit(p pending, origin *screen) tea.Cmd {
	cmd, read, err := editorCommand(p.input)
	if err != nil {
		m.status = err.Error()
		return nil
	}
	return tea.ExecProcess(cmd, func(runErr error) tea.Msg {
		var err error
		p.input, err = read(runErr)
		return editedMsg{p, origin, err}
	})
}

// confirm shows exactly what is about to happen, unless the action only reads.
func (m *model) confirm(p pending) tea.Cmd {
	if p.a.safe {
		return m.execute(p)
	}
	what, err := "", error(nil)
	switch {
	case p.a.preview != nil:
		what, err = p.a.preview(p.original, p.input)
	case p.a.args != nil:
		what = "aws " + strings.Join(expand(p.a.args, p.item.id, p.input), " ")
	}
	profile := m.set.Profile
	if profile == "" {
		profile = "default"
	}
	text := fmt.Sprintf("Action:  %s\nTarget:  %s %s\nProfile: %s\nAccount: %s\n\n%s", p.a.name, p.item.typ, p.item.id, profile, m.account, what)
	if err != nil {
		text += "Cannot run: " + err.Error()
	}
	return m.push(&screen{title: "Confirm", kind: "confirm", text: text, err: nil, pending: &p})
}

// word is what has to be typed to confirm.
func (p pending) word() string {
	if p.a.danger {
		return strings.ToLower(p.a.name)
	}
	return "y"
}

func (p pending) valid() bool {
	if p.a.preview == nil {
		return true
	}
	_, err := p.a.preview(p.original, p.input)
	return err == nil
}

func (m *model) execute(p pending) tea.Cmd {
	if !p.a.safe {
		m.markStale()
	}
	profile, id := m.set.Profile, p.item.id
	return m.push(&screen{title: p.a.name + " " + id, kind: "text", once: true,
		load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
			if p.a.sdk != nil {
				text, err := p.a.sdk(ctx, cfg, p.original, p.input)
				return result{text: text}, err
			}
			cmd := exec.CommandContext(ctx, "aws", expand(p.a.args, id, p.input)...)
			cmd.Env = cliEnv(os.Environ(), profile, cfg.Region, id)
			text, err := run(cmd)
			return result{text: text}, err
		}})
}

// markStale makes every list reload, other tabs included, after a change.
func (m *model) markStale() {
	for _, s := range m.stack {
		all := []*screen{s}
		if s.tabs != nil {
			all = s.tabs.screens
		}
		for _, s := range all {
			if s != nil && !s.keep && s.kind != "text" && (s.kind == "list" || s.load != nil) {
				s.stale = true
			}
		}
	}
}

// command line: anything the aws CLI can do, in the current profile and region.
func (m *model) shell(line string) tea.Cmd {
	line = strings.TrimPrefix(strings.TrimSpace(line), "aws ")
	if line == "" {
		return nil
	}
	m.markStale()
	profile, id := m.set.Profile, m.cmdID
	if isLive(line) {
		env, err := m.env(context.Background(), id)
		if err != nil {
			m.status = err.Error()
			return nil
		}
		return tea.ExecProcess(onTerminal(env, "aws "+line), func(err error) tea.Msg { return cliDoneMsg{err} })
	}
	return m.push(&screen{title: "aws " + line, kind: "text", once: true,
		load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
			cmd := exec.CommandContext(ctx, "sh", "-c", "aws "+line)
			cmd.Env = cliEnv(os.Environ(), profile, cfg.Region, id)
			text, err := run(cmd)
			return result{text: text}, err
		}})
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case accountMsg:
		if msg.gen == m.set.Profile+"/"+m.set.Region {
			m.account = msg.account
		}
	case loginMsg:
		if msg.err != nil {
			m.status = "sign in failed: " + msg.err.Error()
			return m, nil
		}
		return m, tea.Batch(m.whoami(), m.fetch(m.top()))
	case templateMsg:
		if msg.origin != m.top() {
			return m, nil // the user moved on
		}
		m.status = ""
		if msg.err != nil {
			m.status = msg.err.Error()
			return m, nil
		}
		return m, m.edit(msg.p, msg.origin)
	case textMsg:
		switch {
		case msg.err != nil:
			m.status = "cancelled: " + msg.err.Error()
		case msg.origin == m.top():
			return m, msg.then(m, msg.text)
		}
	case editedMsg:
		switch {
		case msg.err != nil:
			m.status = "cancelled: " + msg.err.Error()
		case msg.origin != m.top():
		case msg.p.input == "" || msg.p.a.template != nil && msg.p.input == strings.TrimSpace(msg.p.original):
			m.status = "cancelled: nothing changed"
		default:
			return m, m.confirm(msg.p)
		}
	case cliDoneMsg:
		if msg.err != nil {
			m.status = "command failed: " + msg.err.Error()
		}
		return m, m.fetch(m.top())
	case loadedMsg:
		s := msg.s
		if msg.seq != s.seq {
			return m, nil // an older load finishing late
		}
		s.loading, s.err, s.table, s.text, s.charts, s.facts = false, msg.err, msg.table, msg.text, msg.charts, msg.facts
		if s.once && s != m.top() {
			m.status = "finished: " + s.title
			if msg.err != nil {
				m.status = "FAILED: " + s.title + ": " + clean(msg.err.Error())
			}
		}
		if s.want != "" && msg.err == nil {
			if i := slices.IndexFunc(m.rowsOf(s), func(r row) bool { return r.id == s.want }); i >= 0 {
				s.cursor = i
			} else {
				m.status = s.want + " is not in this profile and region"
			}
			s.want = ""
		}
		if s.tail && s == m.top() {
			s.cursor = max(0, len(m.textLines(s))-m.bodyHeight())
		}
	case watchMsg:
		if !m.watch || int(msg) != m.watchGen {
			return m, nil
		}
		if s := m.top(); watchable(s) {
			return m, tea.Batch(m.fetch(s), m.watchTick())
		}
		return m, m.watchTick()
	case tea.KeyMsg:
		return m, m.key(msg)
	}
	return m, nil
}

func (m *model) key(k tea.KeyMsg) tea.Cmd {
	s := m.top()
	m.status = ""
	if k.String() == "ctrl+c" {
		return tea.Quit
	}
	if m.cmdline != nil {
		switch k.Type {
		case tea.KeyEsc:
			m.cmdline = nil
		case tea.KeyEnter:
			line := *m.cmdline
			m.cmdline = nil
			m.addHistory(line)
			return m.runLine(line)
		case tea.KeyUp, tea.KeyDown:
			step := 1
			if k.Type == tea.KeyDown {
				step = -1
			}
			m.histAt = max(0, min(m.histAt+step, len(m.set.History)))
			*m.cmdline = ""
			if m.histAt > 0 {
				*m.cmdline = m.set.History[len(m.set.History)-m.histAt]
			}
		case tea.KeyTab:
			if c := completions(*m.cmdline); len(c) > 0 {
				*m.cmdline = c[0]
				if c[0] == "region" || c[0] == "profile" || c[0] == "range" {
					*m.cmdline += " "
				}
			}
		case tea.KeyBackspace:
			*m.cmdline = dropLast(*m.cmdline)
		case tea.KeyRunes, tea.KeySpace:
			*m.cmdline += string(k.Runes)
		}
		return nil
	}
	if s.kind == "help" {
		return m.pop()
	}
	if s.kind == "input" {
		switch k.Type {
		case tea.KeyEsc:
			return m.pop()
		case tea.KeyEnter:
			text, submit := s.text, s.submit
			m.stack = m.stack[:len(m.stack)-1]
			return submit(m, text)
		case tea.KeyCtrlE:
			text, submit := s.text, s.submit
			m.stack = m.stack[:len(m.stack)-1]
			return m.editText(text, submit)
		case tea.KeyCtrlU:
			s.text = ""
		case tea.KeyBackspace:
			s.text = dropLast(s.text)
		case tea.KeyRunes, tea.KeySpace:
			s.text += string(k.Runes)
		}
		return nil
	}
	if s.kind == "confirm" {
		p := *s.pending
		switch k.Type {
		case tea.KeyEsc:
			return m.pop()
		case tea.KeyEnter:
			if s.filter == p.word() && p.valid() {
				m.pop()
				return m.execute(p)
			}
			s.filter = ""
		case tea.KeyCtrlE:
			if p.input != "" || p.a.template != nil {
				m.pop()
				return m.edit(p, m.top())
			}
		case tea.KeyUp, tea.KeyPgUp:
			s.cursor = max(0, s.cursor-m.bodyHeight()/2)
		case tea.KeyDown, tea.KeyPgDown:
			s.cursor += m.bodyHeight() / 2
		case tea.KeyBackspace:
			s.filter = dropLast(s.filter)
		case tea.KeyRunes:
			s.filter += string(k.Runes)
		}
		return nil
	}
	// On the home page, just typing searches.
	if s.kind == "home" && (k.Type == tea.KeyRunes || k.Type == tea.KeySpace && s.filter != "") {
		switch string(k.Runes) {
		case ":", "?":
			return m.command(string(k.Runes))
		case "*":
			m.favorite()
		case "/":
			m.filtering = true
		default:
			m.filtering, s.filter, s.cursor = true, s.filter+string(k.Runes), 0
		}
		return nil
	}
	if s.tabs != nil {
		switch k.String() {
		case "tab", "right":
			return m.switchTab(s.tabs.cur + 1)
		case "shift+tab", "left":
			return m.switchTab(s.tabs.cur - 1)
		}
		if key := k.String(); !m.filtering && len(key) == 1 && key >= "1" && key <= "9" {
			if n := int(key[0] - '1'); n < len(s.tabs.names) {
				return m.switchTab(n)
			}
			return nil
		}
	}
	switch k.String() {
	case "up":
		m.move(-1)
	case "down":
		m.move(1)
	case "pgup":
		m.move(-m.bodyHeight())
	case "pgdown":
		m.move(m.bodyHeight())
	case "home":
		m.move(-1 << 30)
	case "end":
		m.move(1 << 30)
	case "enter":
		m.filtering = false
		return m.enter()
	case "esc":
		switch {
		case m.filtering || s.filter != "":
			m.filtering, s.filter, s.cursor = false, "", 0
		case len(s.marks) > 0:
			s.marks = nil
		default:
			return m.pop()
		}
	default:
		if m.filtering {
			switch {
			case k.Type == tea.KeyBackspace:
				s.filter, s.cursor = dropLast(s.filter), 0
				m.filtering = s.filter != "" || s.kind != "home"
			case k.Type == tea.KeyRunes || k.Type == tea.KeySpace:
				s.filter, s.cursor = s.filter+string(k.Runes), 0
			}
			if !strings.HasPrefix(k.String(), "ctrl+") {
				return nil
			}
		}
		return m.command(k.String())
	}
	return nil
}

func (m *model) command(key string) tea.Cmd {
	s := m.top()
	// 1-9 pick straight from a menu.
	if isPopup(s.kind) && len(key) == 1 && key >= "1" && key <= "9" {
		if n := int(key[0] - '1'); n < len(m.visible()) {
			s.cursor = n
			return m.enter()
		}
		return nil
	}
	switch key {
	case "?":
		return m.push(&screen{title: "help", kind: "help"})
	case "o":
		if s.kind == "list" || s.kind == "types" {
			s.sortBy, s.cursor = (s.sortBy+1)%(len(s.table.cols)+1), 0
			if s.kind == "list" {
				if m.set.Sort == nil {
					m.set.Sort = map[string]int{}
				}
				m.set.Sort[s.service] = s.sortBy
				m.save()
			}
		}
	case "q":
		return tea.Quit
	case "backspace", "left", "h":
		return m.pop()
	case "a":
		return m.openActions()
	case "d":
		return m.details()
	case "e", "x":
		return m.rowKey(key)
	case ":":
		r, _ := m.selected()
		if s.kind == "panel" && s.item != nil {
			r = *s.item // $ID is the resource, not the row in its panel
		}
		line := ""
		m.cmdline, m.cmdID, m.histAt = &line, r.id, 0
	case "n":
		if s.add != nil && !s.loading {
			return s.add(m)
		}
		if folder, ok := strings.CutPrefix(s.service, "child:s3:"); ok && s.kind == "list" {
			if !strings.Contains(folder, "/") {
				folder += "/"
			}
			return m.uploadFile(folder)
		}
		typ := cmp.Or(createType[s.service], views[s.service].typ)
		if typ == "" && strings.HasPrefix(s.service, "AWS::") {
			typ = s.service
		}
		if s.kind == "list" && typ != "" {
			return m.start(createAction(typ), row{typ: typ})
		}
	case "k":
		m.move(-1)
	case "j":
		m.move(1)
	case "/":
		m.filtering = true
	case "f":
		if s.kind == "text" && s.tail && s.item != nil {
			return m.searchLogs(s)
		}
		m.favorite()
	case " ":
		if r, ok := m.selected(); ok && s.kind == "list" {
			if s.marks == nil {
				s.marks = map[string]bool{}
			}
			if s.marks[r.id] {
				delete(s.marks, r.id)
			} else {
				s.marks[r.id] = true
			}
			m.move(1)
		}
	case "R":
		m.watch, m.watchGen = !m.watch, m.watchGen+1
		if m.watch {
			m.status = "auto-refresh every 10s (R to stop)"
			return m.watchTick()
		}
		m.status = "auto-refresh off"
	case "l":
		return m.openLogs()
	case "m":
		return m.openMetrics()
	case "y":
		m.copySelected()
	case "O":
		return m.openConsole()
	case "A":
		return m.allRegions()
	case "w":
		if (s.kind == "list" || s.kind == "panel") && !s.loading && len(s.table.rows) > 0 {
			if path, err := export(s.title, "csv", toCSV(s.table.cols, m.visible())); err != nil {
				m.status = "could not save: " + err.Error()
			} else {
				m.status = "saved to " + path
			}
		}
		if s.kind == "text" && !s.loading && s.charts == nil && s.text != "" {
			if path, err := export(s.title, "txt", s.text); err != nil {
				m.status = "could not save: " + err.Error()
			} else {
				m.status = "saved to " + path
			}
		}
	case "p", "g", "ctrl+p", "ctrl+g":
		kind := "profiles"
		if strings.HasSuffix(key, "g") {
			kind = "regions"
		}
		if s.kind == "profiles" || s.kind == "regions" {
			m.pop()
		}
		return m.openPicker(kind)
	case "r":
		return m.fetch(s)
	case "[", "]":
		if s.windowed {
			if key == "[" {
				m.setWindow(max(0, m.window-1))
			} else {
				m.setWindow(min(len(windows)-1, m.window+1))
			}
			return m.fetch(s)
		}
	case "s":
		return m.login()
	}
	return nil
}

func dropLast(s string) string {
	r := []rune(s)
	return string(r[:max(len(r)-1, 0)])
}

// clean makes AWS-supplied text safe to print (log lines and tags are untrusted).
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, ansi.Strip(s))
}

// app animates the spinner while something is loading.
type app struct {
	*model
	spinning bool
}

type tickMsg struct{}

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (a *app) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	if _, ok := msg.(tickMsg); ok {
		a.frame++
		a.spinning = false
	} else {
		_, cmd = a.model.Update(msg)
	}
	if !a.spinning && slices.ContainsFunc(a.stack, func(s *screen) bool { return s.loading }) {
		a.spinning = true
		cmd = tea.Batch(cmd, tick())
	}
	return a, cmd
}

func (a *app) Init() tea.Cmd { return tea.Batch(a.model.Init(), tick()) }
