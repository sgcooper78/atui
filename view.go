package main

// All drawing. A frame is: header, one bordered panel (plus a popup on top for
// menus and dialogs), breadcrumbs and a status line.

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func fg(c string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(c)) }

func chip(c string) lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color(c))
}

const (
	cOrange = "214"
	cCyan   = "45"
	cBlue   = "39"
	cGreen  = "42"
	cRed    = "203"
	cYellow = "221"
	cPurple = "141"
	cPink   = "205"
	cDim    = "243"
	cWhite  = "255"
)

var (
	dimSt  = fg(cDim)
	boldSt = fg(cWhite).Bold(true)
	errSt  = fg(cRed).Bold(true)
	starSt = fg(cYellow).Bold(true)
	headSt = fg(cOrange).Bold(true)
	curSt  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("16")).Background(lipgloss.Color(cCyan))
)

var logo = []string{
	`        _         _ `,
	`   __ _| |_ _   _(_)`,
	`  / _' | __| | | | |`,
	` | (_| | |_| |_| | |`,
	`  \__,_|\__|\__,_|_|`,
}

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type category struct {
	name, color string
	ids         []string
}

// Home sections. A built-in missing from every section goes in the first one.
var categories = []category{
	{"Compute", cOrange, []string{"lambda", "ec2", "AWS::ECS::Cluster", "AWS::EKS::Cluster", "AWS::ECR::Repository", "AWS::AutoScaling::AutoScalingGroup", "batch", "apprunner", "beanstalk", "amis", "AWS::EC2::Volume", "snapshots", "layers", "lightsail"}},
	{"Storage & Data", cGreen, []string{"AWS::S3::Bucket", "AWS::DynamoDB::Table", "AWS::RDS::DBInstance", "AWS::RDS::DBCluster", "elasticache", "AWS::Redshift::Cluster", "opensearch", "AWS::EFS::FileSystem", "backup", "athena", "glue"}},
	{"Networking", cPurple, []string{"AWS::EC2::VPC", "AWS::EC2::Subnet", "AWS::EC2::SecurityGroup", "eips", "AWS::EC2::NatGateway", "AWS::ElasticLoadBalancingV2::LoadBalancer", "AWS::ElasticLoadBalancingV2::TargetGroup", "AWS::Route53::HostedZone", "AWS::CloudFront::Distribution", "AWS::ApiGateway::RestApi", "AWS::ApiGatewayV2::Api", "appsync"}},
	{"Messaging & Flow", cBlue, []string{"AWS::SQS::Queue", "AWS::SNS::Topic", "AWS::StepFunctions::StateMachine", "AWS::Events::Rule", "AWS::Kinesis::Stream", "AWS::KinesisFirehose::DeliveryStream", "schedules", "AWS::SES::EmailIdentity"}},
	{"Security", cRed, []string{"AWS::IAM::Role", "AWS::IAM::User", "AWS::SecretsManager::Secret", "AWS::SSM::Parameter", "AWS::KMS::Key", "AWS::Cognito::UserPool", "certificates", "accounts"}},
	{"Monitoring", cPink, []string{"logs", "alarms", "dashboards", "trails", "costs", "health"}},
	{"Deploy", cCyan, []string{"AWS::CloudFormation::Stack", "AWS::CodePipeline::Pipeline", "AWS::CodeBuild::Project", "codedeploy", "amplify", "types"}},
}

const favGroup = "★ Favorites"

func groupColor(name string) string {
	if name == pinGroup {
		return cYellow
	}
	if name == recentGroup {
		return cBlue
	}
	for _, c := range categories {
		if c.name == name {
			return c.color
		}
	}
	return cYellow
}

func isPopup(kind string) bool {
	switch kind {
	case "actions", "profiles", "regions", "confirm", "help", "input", "choice":
		return true
	}
	return false
}

// ---- geometry ----

func (m *model) tall() bool { return m.h >= 22 && m.w >= 80 }
func (m *model) headerLines() int {
	if m.tall() {
		return 6
	}
	return 1
}

// bodyHeight is the lines inside the panel: the frame minus header, two panel
// borders, breadcrumbs and status.
func (m *model) bodyHeight() int {
	h := m.h - m.headerLines() - 4
	if m.base().tabs != nil {
		h-- // the tab bar
	}
	return max(h, 1)
}

// base is the screen filling the panel, under any popups.
func (m *model) base() *screen {
	i := len(m.stack) - 1
	for i > 0 && isPopup(m.stack[i].kind) {
		i--
	}
	return m.stack[i]
}
func (m *model) innerWidth() int { return max(m.w-4, 16) }

func padTo(s string, n int) string {
	s = ansi.Truncate(s, max(n, 0), "…")
	return s + strings.Repeat(" ", max(n-ansi.StringWidth(s), 0))
}

// box draws a rounded border h lines tall with the title set into the top edge.
func box(title string, lines []string, w, h int, color string) []string {
	border, inner := fg(color), max(w-2, 1)
	title = ansi.Truncate(title, max(inner-4, 0), "…")
	left := max((inner-ansi.StringWidth(title))/2, 0)
	right := max(inner-left-ansi.StringWidth(title), 0)
	out := []string{border.Render("╭"+strings.Repeat("─", left)) + title + border.Render(strings.Repeat("─", right)+"╮")}
	for i := 0; i < h-2; i++ {
		l := ""
		if i < len(lines) {
			l = " " + lines[i]
		}
		out = append(out, border.Render("│")+padTo(l, inner)+border.Render("│"))
	}
	return append(out, border.Render("╰"+strings.Repeat("─", inner)+"╯"))
}

// overlay draws top centred on frame.
func overlay(frame, top []string, width int) {
	if len(top) == 0 {
		return
	}
	w := ansi.StringWidth(top[0])
	x, y := max((width-w)/2, 0), max((len(frame)-len(top))/2, 0)
	for i, l := range top {
		if y+i >= len(frame) {
			break
		}
		bg := padTo(frame[y+i], width)
		frame[y+i] = ansi.Truncate(bg, x, "") + "\x1b[0m" + l + "\x1b[0m" + ansi.TruncateLeft(bg, x+w, "")
	}
}

// ---- frame ----

type hint struct{ key, what string }

func (m *model) hints(s *screen) []hint {
	var h []hint
	if s.tabs != nil && len(s.tabs.names) > 1 {
		h = append(h, hint{"←→ tab", "switch tab"})
	}
	tabbed := h
	switch s.kind {
	case "home":
		return []hint{{"type", "to search"}, {"enter", "open"}, {"↑↓", "move"}, {"*", "favorite"}, {"esc", "clear"},
			{":", "command"}, {"^p", "profile"}, {"^g", "region"}, {"?", "help"}, {"^c", "quit"}}
	case "resource":
		h = []hint{{"enter", "do it"}, {"↑↓", "move"}, {"a", "actions"}, {"[ ]", "time range"}}
	case "panel":
		h = []hint{{"enter", "open/run"}, {"e", "edit"}, {"x", "remove"}, {"n", "new"}, {"↑↓", "move"}}
	case "types":
		h = []hint{{"enter", "open"}, {"f", "favorite"}}
	case "list":
		h = []hint{{"enter", "open"}, {"d", "details"}, {"a", "actions"}, {"l", "logs"}, {"m", "metrics"}, {"n", "new"}, {"f", "pin"}, {"o", "sort"}, {"space", "pick"}, {"R", "watch"}, {"A", "all regions"}, {"y", "copy"}, {"O", "console"}, {"w", "csv"}}
	default:
		h = []hint{{"↑↓", "scroll"}}
		if s.item != nil {
			h = append(h, hint{"a", "actions"})
		}
		if s.tail {
			h = append(h, hint{"f", "search AWS"})
		}
		if s.kind == "text" && s.charts == nil {
			h = append(h, hint{"w", "save to file"}, hint{"y", "copy"})
		}
		if s.windowed {
			h = append(h, hint{"[ ]", "time range"})
		}
	}
	if len(tabbed) > 0 && (len(h) == 0 || h[0] != tabbed[0]) {
		h = append(tabbed, h...)
	}
	return append(h, hint{"/", "filter"}, hint{":", "command"}, hint{"p", "profile"}, hint{"g", "region"},
		hint{"r", "refresh"}, hint{"?", "help"}, hint{"esc", "back"}, hint{"q", "quit"})
}

func (m *model) header(s *screen) []string {
	profile, region := m.set.Profile, m.set.Region
	if profile == "" {
		profile = "default"
	}
	account := m.account
	if account == "" {
		account = "…"
	}
	if f := strings.Fields(account); region == "" && len(f) == 2 {
		region = f[1]
	}
	if f := strings.Fields(account); len(f) == 2 {
		account = f[0]
	}
	if region == "" {
		region = "profile default"
	}
	if !m.tall() {
		return []string{chip(cOrange).Render(" atui ") + " " + headSt.Render(profile) + dimSt.Render(" · ") + fg(cCyan).Render(region) + dimSt.Render(" · "+account+" · ? help")}
	}
	info := []struct{ k, v, c string }{
		{"Profile", profile, cOrange},
		{"Account", account, cWhite},
		{"Region", region, cCyan},
		{"Range", "last " + short(windows[m.window]), cPurple},
		{"Favorites", fmt.Sprint(len(m.set.Favorites)), cYellow},
	}
	hints := m.hints(s)
	out := make([]string, 6)
	for i := range out {
		line := ""
		if i < len(info) {
			line = dimSt.Render(padTo(" "+info[i].k+":", 12)) + fg(info[i].c).Bold(true).Render(ansi.Truncate(info[i].v, 24, "…"))
		}
		line = padTo(line, 38)
		// Key hints flow down columns of five.
		for col := 0; col*5 < len(hints) && 38+(col+1)*17 <= m.w; col++ {
			cell := ""
			if n := col*5 + i; i < 5 && n < len(hints) {
				cell = fg(cBlue).Bold(true).Render("<"+hints[n].key+">") + " " + dimSt.Render(hints[n].what)
			}
			line += padTo(cell, 17)
		}
		if i < len(logo) {
			if gap := m.w - ansi.StringWidth(line) - 23; gap >= 0 {
				line += strings.Repeat(" ", gap) + headSt.Render(logo[i])
			}
		}
		out[i] = line
	}
	return out
}

func (m *model) crumbs() string {
	var parts []string
	for i, s := range m.stack {
		color := "66"
		if i == len(m.stack)-1 {
			color = cOrange
		}
		name := clean(s.title)
		if s.kind == "confirm" {
			name = "confirm"
		}
		parts = append(parts, chip(color).Render(" "+ansi.Truncate(name, 28, "…")+" "))
	}
	line := strings.Join(parts, dimSt.Render("›"))
	if over := ansi.StringWidth(line) - m.w; over > 0 {
		line = ansi.TruncateLeft(line, over+1, "…")
	}
	return line
}

func (m *model) statusLine() string {
	switch {
	case m.cmdline != nil:
		line := chip(cPurple).Render(" : ") + " " + boldSt.Render(*m.cmdline) + fg(cPurple).Render("█")
		if *m.cmdline == "" {
			line += dimSt.Render("  ec2 · s3 · region · profile · or any aws command")
		} else if c := completions(*m.cmdline); len(c) > 0 {
			line += dimSt.Render("  tab: " + strings.Join(c[:min(len(c), 6)], "  "))
		}
		if over := ansi.StringWidth(line) - m.w; over > 0 {
			line = ansi.TruncateLeft(line, over+1, "…")
		}
		return line
	case m.filtering:
		return chip(cGreen).Render(" filter ") + " " + boldSt.Render(m.top().filter) + fg(cGreen).Render("█")
	case m.status != "":
		color := cCyan
		if strings.Contains(m.status, "FAILED") || strings.Contains(m.status, "failed") || strings.Contains(m.status, "could not") {
			color = cRed
		}
		return chip(color).Render(" ! ") + " " + fg(color).Render(clean(m.status))
	}
	return ""
}

func (m *model) View() string {
	s, top := m.base(), m.top()

	h := m.bodyHeight()
	title := boldSt.Render(" "+ansi.Truncate(clean(s.title), m.w/2, "…")) + " "
	var body []string
	color := "67"
	switch {
	case s.loading && len(s.table.rows) == 0 && s.text == "" && s.charts == nil: // a reload keeps the old content up
		body = m.centered([]string{fg(cOrange).Bold(true).Render(spinFrames[m.frame%len(spinFrames)]) + boldSt.Render("  working…"), "", dimSt.Render(clean(s.title))})
	case s.err != nil:
		color = cRed
		body = []string{"", errSt.Render("✗ Something went wrong"), ""}
		for _, l := range strings.Split(ansi.Wrap(clean(s.err.Error()), m.innerWidth(), ""), "\n") {
			body = append(body, fg(cRed).Render(l))
		}
		body = append(body, "", keyHelp("r", "retry")+"   "+keyHelp("s", "sign in")+"   "+keyHelp("p", "switch profile"))
	case s.kind == "home":
		body = m.homeLines(s)
	case s.kind == "resource":
		body = m.resourceLines(s)
	case s.kind == "text":
		lines := m.textLines(s)
		start := max(0, min(s.cursor, len(lines)-h))
		body = lines[start:min(len(lines), start+h)]
		if len(lines) > h {
			title += dimSt.Render(fmt.Sprintf("%d%% ", (start+h)*100/len(lines)))
		}
	default:
		body = m.tableLines(s)
		title += fg(cCyan).Bold(true).Render(fmt.Sprintf("[%d] ", len(m.rowsOf(s))))
	}
	if s.loading || m.watch && watchable(s) {
		title += fg(cGreen).Render("⟳ ")
	}
	if len(s.marks) > 0 {
		title += chip(cYellow).Render(fmt.Sprintf(" %d picked ", len(s.marks))) + " "
	}
	if s.windowed {
		title += fg(cPurple).Render("last " + short(windows[m.window]) + " ")
	}
	if s.filter != "" && !isPopup(top.kind) {
		title += chip(cGreen).Render(" /"+s.filter+" ") + " "
	}

	rows := h + 2
	if s.tabs != nil {
		body, rows = append([]string{m.tabBar(s.tabs)}, body...), rows+1
	}
	panel := box(title, body, m.w, rows, color)
	if isPopup(top.kind) {
		overlay(panel, m.popup(top), m.w)
	}
	out := append(m.header(top), panel...)
	out = append(out, m.crumbs(), m.statusLine())
	for i := range out {
		out[i] = ansi.Truncate(out[i], m.w, "…")
	}
	return strings.Join(out, "\n")
}

// tabBar lists a resource's tabs by number, keeping the current one in view.
func (m *model) tabBar(t *tabset) string {
	var parts []string
	before := 0
	for i, name := range t.names {
		label := fmt.Sprintf(" %d %s ", i+1, name)
		if i == t.cur {
			parts = append(parts, curSt.Render(label))
		} else {
			parts = append(parts, fg(cBlue).Render(label))
		}
		if i <= t.cur {
			before += ansi.StringWidth(label) + 1
		}
	}
	line := strings.Join(parts, dimSt.Render("│"))
	if over := before - m.innerWidth(); over > 0 {
		line = ansi.TruncateLeft(line, over+1, "…")
	}
	return line
}

func keyHelp(key, what string) string {
	return fg(cBlue).Bold(true).Render("<"+key+">") + " " + dimSt.Render(what)
}

func (m *model) centered(lines []string) []string {
	out := make([]string, max((m.bodyHeight()-len(lines))/2, 0))
	for _, l := range lines {
		out = append(out, strings.Repeat(" ", max((m.innerWidth()-ansi.StringWidth(l))/2, 0))+l)
	}
	return out
}

// ---- home ----

func alias(id string) string {
	best := ""
	for a, target := range aliases {
		if target == id && (best == "" || len(a) < len(best)) {
			best = a
		}
	}
	return best
}

// serviceActions are the actions a service's resources offer.
func serviceActions(id string) []action {
	v := views[id]
	if v.acts != nil {
		return v.acts
	}
	typ := cmp.Or(createType[id], v.typ)
	if typ == "" && strings.HasPrefix(id, "AWS::") {
		typ = id
	}
	if typ == "" {
		return nil
	}
	return actionsFor(row{typ: typ})
}

// preview describes the service under the cursor.
func (m *model) preview(r row) []string {
	color := groupColor(r.group)
	if key, ok := strings.CutPrefix(r.id, "pin:"); ok {
		svc, _, _ := strings.Cut(key, "|")
		return []string{"", fg(color).Bold(true).Render(clean(r.cells[0])), dimSt.Render("Pinned in " + r.cells[1]), "",
			dimSt.Render("Enter   ") + "open " + clean(svc) + " on this item", dimSt.Render("*       ") + "unpin"}
	}
	if verb, ok := strings.CutPrefix(r.id, "cmd:"); ok {
		return []string{"", fg(color).Bold(true).Render(r.cells[0]), "", dimSt.Render("Also    ") + chip(cPurple).Render(" :"+verb+" ")}
	}
	lines := []string{"", fg(color).Bold(true).Render(r.cells[0]), dimSt.Render(r.group), ""}
	if a := alias(r.id); a != "" {
		lines = append(lines, dimSt.Render("Jump    ")+chip(cPurple).Render(" :"+a+" "))
	}
	v, ok := views[r.id]
	if ok {
		var cols []string
		for _, c := range v.cols {
			title, _, _ := strings.Cut(c, "=")
			cols = append(cols, title)
		}
		lines = append(lines, dimSt.Render("Shows   ")+strings.Join(cols, ", "))
	}
	switch {
	case r.id == "AWS::S3::Bucket":
		lines = append(lines, dimSt.Render("Enter   ")+"browse folders and files")
	case r.id == "AWS::ECS::Cluster":
		lines = append(lines, dimSt.Render("Enter   ")+"services in the cluster")
	case ok && v.drill != nil:
		lines = append(lines, dimSt.Render("Enter   ")+strings.ToLower(v.drill.name))
	}
	if acts := serviceActions(r.id); len(acts) > 0 {
		lines = append(lines, "", headSt.Render("Actions"))
		for _, a := range acts {
			icon, c := actionStyle(a)
			lines = append(lines, "  "+fg(c).Render(icon)+" "+a.name)
		}
	}
	return lines
}

func (m *model) homeLines(s *screen) []string {
	rows := m.rowsOf(s)
	if len(rows) == 0 {
		msg := []string{dimSt.Render("nothing matches"), "", keyHelp("esc", "clear")}
		if strings.Contains(strings.TrimSpace(s.filter), " ") {
			msg = append(msg, keyHelp("enter", "run as  aws "+strings.TrimSpace(s.filter)))
		}
		return m.centered(msg)
	}
	s.cursor = max(0, min(s.cursor, len(rows)-1))
	width := m.innerWidth()
	side := 0
	if width >= 76 {
		side = width - 46
		width = 46
	}
	var list []string
	line, group := 0, ""
	for i, r := range rows {
		color := groupColor(r.group)
		section := r.group
		if s.filter != "" {
			section = "Results"
		}
		if section != group {
			group = section
			if i > 0 {
				list = append(list, "")
			}
			head := " " + group + " "
			list = append(list, fg(color).Bold(true).Render("──"+head+strings.Repeat("─", max(width-ansi.StringWidth(head)-4, 0))))
		}
		if i == s.cursor {
			line = len(list)
		}
		mark := fg(color).Render("▪ ")
		if slices.Contains(m.set.Favorites, r.id) {
			mark = starSt.Render("★ ")
		}
		key := ""
		if a := alias(r.id); a != "" {
			key = ":" + a
		}
		if verb, ok := strings.CutPrefix(r.id, "cmd:"); ok {
			key = ":" + verb
		}
		label := clean(r.cells[0])
		name := padTo(label, width-20)
		if i == s.cursor && s == m.top() {
			list = append(list, curSt.Render(padTo(" ▶ "+name+key, width-2)))
		} else {
			list = append(list, "   "+mark+padTo(label, width-22)+dimSt.Render(key))
		}
	}
	h := m.bodyHeight()
	start := max(0, min(line-h/2, len(list)-h))
	list = list[start:min(len(list), start+h)]
	if side == 0 {
		return list
	}
	panel := box(boldSt.Render(" Details "), m.preview(rows[s.cursor]), side, h, groupColor(rows[s.cursor].group))
	out := make([]string, h)
	for i := range out {
		var l string
		if i < len(list) {
			l = list[i]
		}
		out[i] = padTo(l, width) + panel[i]
	}
	return out
}

// ---- resource page ----

// resourceLines shows the facts about one thing above everything you can do with it.
func (m *model) resourceLines(s *screen) []string {
	rows := m.rowsOf(s)
	s.cursor = max(0, min(s.cursor, len(rows)-1))
	width, height := m.innerWidth(), m.bodyHeight()

	cols := 1
	if width >= 100 {
		cols = 2
	}
	// Facts get at most 40% of the panel; the menu is what matters.
	n := min(len(s.facts), max(height*3/10, 2)*cols)
	var out []string
	for i := 0; i < n; i += cols {
		line := ""
		for _, f := range s.facts[i:min(i+cols, n)] {
			cellText := dimSt.Render(padTo(clean(f[0]), 24)) + " " + boldSt.Render(clean(f[1]))
			line += padTo(cellText, width/cols-1) + " "
		}
		out = append(out, line)
	}
	if n < len(s.facts) {
		out = append(out, dimSt.Render(fmt.Sprintf("+ %d more in “Everything as JSON”", len(s.facts)-n)))
	}

	if len(s.charts) > 0 {
		out = append(out, "", dimSt.Render("Last "+short(windows[s.window])+"  (Metrics tab for full charts)"))
		for _, c := range s.charts[:min(len(s.charts), max(height/6, 2))] {
			last, peak := math.NaN(), 0.0
			for _, v := range c.values {
				if !math.IsNaN(v) {
					last, peak = v, max(peak, v)
				}
			}
			value, graph := "no data", ""
			if !math.IsNaN(last) {
				value = fmt.Sprintf("last %.4g  peak %.4g", last, peak)
				graph = bars(c.values, max(min(width-64, 60), 10), 1)[0]
			}
			out = append(out, padTo(clean(c.name), 30)+fg(cCyan).Render(graph)+"  "+dimSt.Render(value))
		}
	}

	var menu []string
	line, group := 0, ""
	for i, r := range rows {
		color := cCyan
		if r.group == "Danger" {
			color = cRed
		}
		if r.group != group {
			group = r.group
			head := " " + group + " "
			menu = append(menu, "", fg(color).Bold(true).Render("──"+head+strings.Repeat("─", max(width-ansi.StringWidth(head)-4, 0))))
		}
		icon, c := "▸", cCyan
		if r.act != nil {
			icon, c = actionStyle(*r.act)
		}
		label := clean(r.cells[0])
		if i == s.cursor {
			line = len(menu)
		}
		if i == s.cursor && s == m.top() {
			menu = append(menu, curSt.Render(padTo(" ▶ "+label, width-2)))
		} else {
			menu = append(menu, "   "+fg(c).Render(icon)+" "+label)
		}
	}
	room := max(height-len(out), 1)
	start := max(0, min(line-room/2, len(menu)-room))
	return append(out, menu[start:min(len(menu), start+room)]...)
}

// ---- tables ----

// stateColor colours the status words AWS uses; "" means it is not one.
func stateColor(v string) string {
	switch l := strings.ToLower(v); {
	case l == "running" || l == "ok" || l == "active" || l == "available" || l == "enabled" || strings.HasSuffix(v, "_COMPLETE") && !strings.Contains(v, "ROLLBACK") && !strings.HasPrefix(v, "DELETE"):
		return cGreen
	case l == "stopped" || l == "terminated" || l == "alarm" || l == "failed" || strings.Contains(v, "FAILED") || strings.Contains(v, "ROLLBACK"):
		return cRed
	case l == "pending" || l == "stopping" || l == "shutting-down" || l == "insufficient_data" || strings.HasSuffix(v, "_IN_PROGRESS"):
		return cYellow
	}
	return ""
}

func (m *model) tableLines(s *screen) []string {
	rows := m.rowsOf(s)
	s.cursor = max(0, min(s.cursor, len(rows)-1))
	width := make([]int, len(s.table.cols))
	for i, c := range s.table.cols {
		width[i] = ansi.StringWidth(c) + 2
	}
	stateCol := -1
	for _, r := range rows {
		for i, c := range r.cells {
			w := ansi.StringWidth(clean(c))
			if i < len(s.table.cols) && s.table.cols[i] == "State" {
				stateCol, w = i, w+2
			}
			width[i] = max(width[i], min(w, 46))
		}
	}

	// A coloured tally above the table when the rows have a state.
	var out []string
	if stateCol >= 0 {
		count := map[string]int{}
		for _, r := range rows {
			count[clean(r.cells[stateCol])]++
		}
		var names []string
		for n := range count {
			names = append(names, n)
		}
		slices.Sort(names)
		var parts []string
		for _, n := range names {
			c := stateColor(n)
			if c == "" {
				c = cDim
			}
			parts = append(parts, fg(c).Render(fmt.Sprintf("● %d %s", count[n], n)))
		}
		out = append(out, strings.Join(parts, "   "))
	}

	head := "  "
	for i, c := range s.table.cols {
		label := strings.ToUpper(strings.TrimSpace(c))
		if s.sortBy == i+1 {
			label += " ▲"
		}
		head += headSt.Render(padTo(label, width[i])) + "  "
	}
	out = append(out, head)
	if len(rows) == 0 {
		return append(out, "", dimSt.Render("  Nothing here. ")+keyHelp("g", "try another region"))
	}
	h := max(m.bodyHeight()-len(out), 1)
	if isPopup(s.kind) {
		h = max(h-4, 1)
	}
	start := max(0, min(s.cursor-h/2, len(rows)-h))
	for i := start; i < min(len(rows), start+h); i++ {
		r, selected := rows[i], i == s.cursor && s == m.top()
		line := "  "
		if s.kind == "list" && slices.Contains(m.set.Pinned, m.pinKey(s, r)) {
			line = "★ "
			if !selected {
				line = starSt.Render(line)
			}
		}
		if s.marks[r.id] {
			line = "✓ "
			if !selected {
				line = fg(cGreen).Bold(true).Render(line)
			}
		}
		for n, c := range r.cells {
			c = clean(c)
			color := stateColor(c)
			if n == stateCol {
				c = "● " + c
			}
			if n < len(r.cells)-1 {
				c = padTo(c, width[n]) + "  "
			}
			switch {
			case selected:
			case color != "":
				c = fg(color).Render(c)
			case n == 0:
				c = boldSt.Render(c)
			default:
				c = fg("250").Render(c)
			}
			line += c
		}
		if selected {
			line = curSt.Render(padTo(line, m.innerWidth()))
		}
		out = append(out, line)
	}
	return out
}

// ---- text: JSON, logs, command output and charts ----

var (
	logLine = regexp.MustCompile(`^\d\d-\d\d \d\d:\d\d:\d\d  `)
	jsonKey = regexp.MustCompile(`^(\s*)("(?:[^"\\]|\\.)*")(\s*:\s*)(.*)$`)
)

func jsonValue(v string) string {
	bare := strings.TrimSuffix(v, ",")
	switch {
	case bare == "":
		return v
	case strings.HasPrefix(bare, `"`):
		return fg(cGreen).Render(v)
	case bare == "true" || bare == "false" || bare == "null":
		return fg(cPurple).Render(v)
	case unicode.IsDigit(rune(bare[0])) || bare[0] == '-':
		return fg(cOrange).Render(v)
	}
	return v
}

// paint colours one already-wrapped piece of the line it came from.
func paint(piece, whole string, first bool) string {
	prefix := ""
	if first && logLine.MatchString(piece) {
		prefix, piece = dimSt.Render(piece[:16]), piece[16:]
	}
	up := strings.ToUpper(whole)
	switch {
	case strings.Contains(up, "ERROR") || strings.Contains(up, "EXCEPTION") || strings.Contains(up, "FATAL") || strings.Contains(up, "TRACEBACK"):
		return prefix + fg(cRed).Render(piece)
	case strings.Contains(up, "WARN"):
		return prefix + fg(cYellow).Render(piece)
	case logLine.MatchString(whole) && (strings.Contains(whole, "  START ") || strings.Contains(whole, "  END ") || strings.Contains(whole, "  REPORT ")):
		return prefix + fg("67").Render(piece)
	case strings.HasPrefix(whole, "- "):
		return fg(cRed).Render(piece)
	case strings.HasPrefix(whole, "+ "):
		return fg(cGreen).Render(piece)
	case strings.HasPrefix(whole, "@@"):
		return fg(cCyan).Render(piece)
	}
	if k := jsonKey.FindStringSubmatch(piece); k != nil {
		return prefix + k[1] + fg(cCyan).Render(k[2]) + dimSt.Render(k[3]) + jsonValue(k[4])
	}
	if t := strings.TrimLeft(piece, " "); strings.HasPrefix(t, `"`) {
		return prefix + piece[:len(piece)-len(t)] + jsonValue(t)
	}
	return prefix + piece
}

// textLines is everything a text screen can scroll through.
func (m *model) textLines(s *screen) []string {
	if s.charts != nil {
		return m.chartLines(s)
	}
	key := fmt.Sprintf("%d|%s|%d|%d", m.innerWidth(), s.filter, len(s.text), s.seq)
	if s.cacheKey == key {
		return s.cache
	}
	var out []string
	f := strings.ToLower(s.filter)
	for _, l := range strings.Split(s.text, "\n") {
		if l = clean(l); !strings.Contains(strings.ToLower(l), f) {
			continue
		}
		for i, piece := range strings.Split(ansi.Hardwrap(l, m.innerWidth(), true), "\n") {
			out = append(out, paint(piece, l, i == 0))
		}
	}
	s.cacheKey, s.cache = key, out
	return out
}

// bars draws values as a filled chart, height rows by width columns.
func bars(v []float64, width, height int) []string {
	hi := 0.0
	for _, x := range v {
		if !math.IsNaN(x) {
			hi = max(hi, x)
		}
	}
	levels := []rune(" ▁▂▃▄▅▆▇█")
	rows := make([][]rune, height)
	for r := range rows {
		rows[r] = []rune(strings.Repeat(" ", width))
	}
	for x := 0; x < width && len(v) > 0; x++ {
		// The peak of the points this column covers, so spikes are never dropped.
		from, to := x*len(v)/width, max((x+1)*len(v)/width, x*len(v)/width+1)
		peak := math.NaN()
		for _, p := range v[from:to] {
			if !math.IsNaN(p) && (math.IsNaN(peak) || p > peak) {
				peak = p
			}
		}
		if math.IsNaN(peak) {
			continue
		}
		n := 1 // a zero is still a datapoint
		if hi > 0 {
			n = max(1, int(peak/hi*float64(height*8)+0.5))
		}
		for r := 0; r < height; r++ {
			rows[height-1-r][x] = levels[max(0, min(n-r*8, 8))]
		}
	}
	out := make([]string, height)
	for r := range rows {
		out[r] = string(rows[r])
	}
	return out
}

func (m *model) chartLines(s *screen) []string {
	per := 1
	if m.innerWidth() >= 100 {
		per = 2
	}
	width := m.innerWidth() / per
	palette := []string{cCyan, cGreen, cPurple, cOrange, cBlue, cPink}
	out := []string{dimSt.Render(clean(s.text))}
	var row []string
	for i, c := range s.charts {
		color := palette[i%len(palette)]
		if strings.Contains(c.name, "Error") || strings.Contains(c.name, "Failed") {
			color = cRed
		} else if strings.Contains(c.name, "Throttle") {
			color = cYellow
		}
		lo, hi, last, sum, n := math.Inf(1), math.Inf(-1), 0.0, 0.0, 0
		for _, x := range c.values {
			if !math.IsNaN(x) {
				lo, hi, last, sum, n = min(lo, x), max(hi, x), x, sum+x, n+1
			}
		}
		var lines []string
		if n == 0 {
			lines = []string{"", "", "", dimSt.Render("no data in this range"), "", "", ""}
		} else {
			for _, l := range bars(c.values, width-6, 6) {
				lines = append(lines, fg(color).Render(l))
			}
			lines = append(lines, dimSt.Render("last ")+boldSt.Render(fmt.Sprintf("%.5g", last))+
				dimSt.Render(fmt.Sprintf("  avg %.5g  min %.5g  max %.5g", sum/float64(n), lo, hi)))
		}
		panel := box(fg(color).Bold(true).Render(" "+c.name+" ")+dimSt.Render(c.stat+" "), lines, width, 9, color)
		if row == nil {
			row = panel
		} else {
			for j := range row {
				row[j] += panel[j]
			}
		}
		if (i+1)%per == 0 || i == len(s.charts)-1 {
			out, row = append(out, row...), nil
		}
	}
	return out
}

// ---- popups ----

func actionStyle(a action) (icon, color string) {
	switch {
	case a.danger || a.name == "Delete":
		return "✗", cRed
	case a.interactive:
		return "❯", cPink
	case a.prompt:
		return "…", cPurple
	case a.safe:
		return "◉", cGreen
	}
	return "◆", cOrange
}

func (m *model) popup(s *screen) []string {
	maxH := max(m.bodyHeight(), 5)
	switch s.kind {
	case "input":
		w := min(m.w-4, 80)
		// The end of a long value stays in view.
		value := clean(s.text)
		if over := ansi.StringWidth(value) - (w - 7); over > 0 {
			value = ansi.TruncateLeft(value, over+1, "…")
		}
		lines := []string{"", boldSt.Render(value) + fg(cCyan).Render("█"), "",
			keyHelp("enter", "ok") + "  " + keyHelp("esc", "cancel") + "  " + keyHelp("ctrl+u", "clear") + "  " + keyHelp("ctrl+e", "editor")}
		return box(chip(cCyan).Render(" "+ansi.Truncate(clean(s.title), w-8, "…")+" "), lines, w, len(lines)+2, cCyan)
	case "confirm":
		w := min(m.w-4, 96)
		var lines []string
		for _, l := range strings.Split(s.text, "\n") {
			l = clean(l)
			for i, piece := range strings.Split(ansi.Hardwrap(l, w-4, true), "\n") {
				if k, v, ok := strings.Cut(piece, ":"); ok && i == 0 && (k == "Action" || k == "Target" || k == "Profile" || k == "Account") {
					lines = append(lines, dimSt.Render(k+":")+boldSt.Render(v))
				} else {
					lines = append(lines, paint(piece, l, i == 0))
				}
			}
		}
		h := max(maxH-6, 1)
		s.cursor = max(0, min(s.cursor, len(lines)-h))
		shown := append([]string{""}, lines[s.cursor:min(len(lines), s.cursor+h)]...)
		color, title := cOrange, " Confirm change "
		if s.pending.a.danger {
			color, title = cRed, " ⚠ Destructive action "
		}
		if s.pending.valid() {
			shown = append(shown, "", dimSt.Render("Type ")+chip(color).Render(" "+s.pending.word()+" ")+dimSt.Render(" then enter: ")+boldSt.Render(s.filter)+fg(color).Render("█"))
		} else {
			shown = append(shown, "", errSt.Render("This cannot run as it is."))
		}
		shown = append(shown, keyHelp("esc", "cancel")+"  "+keyHelp("↑↓", "scroll")+"  "+keyHelp("ctrl+e", "edit again"))
		return box(chip(color).Render(title), shown, w, len(shown)+2, color)

	case "help":
		var lines []string
		for _, g := range []struct {
			title string
			keys  []hint
		}{
			{"Move", []hint{{"↑↓ j k", "up and down"}, {"enter", "open / drill in"}, {"d", "details"}, {"esc", "back"}, {"type", "search (home)"}}},
			{"Resource", []hint{{"a", "actions menu"}, {"l", "CloudWatch logs"}, {"m", "CloudWatch metrics"}, {"n", "create new"}, {"f", "pin (* on home)"}, {"e x n", "edit/remove/new"}, {"←→ tab", "switch tabs"}}},
			{"View", []hint{{"/", "filter"}, {"o", "sort by next column"}, {"[ ]", "time range"}, {"r R", "refresh / watch"}, {"w", "save text or CSV"}, {"y O", "copy / web console"}, {"A", "all regions"}, {"space", "pick several"}}},
			{"Session", []hint{{":", "command (below)"}, {"p ^p", "switch profile"}, {"g ^g", "switch region"}, {"s", "sign in"}, {"q ^c", "quit"}}},
			{"Commands", []hint{{":ec2 :s3", "jump to a service"}, {":find x", "search everything"}, {":region", "us-west-2"}, {":profile", "prod"}, {":range", "3h"}, {":<aws…>", "run the CLI"}}},
		} {
			lines = append(lines, headSt.Render(g.title))
			for _, k := range g.keys {
				lines = append(lines, "  "+fg(cBlue).Bold(true).Render(padTo(k.key, 9))+k.what)
			}
		}
		// Two columns (Move and Resource, then View and Session) when too tall.
		w := 44
		if len(lines) > maxH-2 && m.w >= 80 {
			split := slices.Index(lines, headSt.Render("View"))
			left, right := lines[:split], lines[split:]
			lines = make([]string, max(len(left), len(right)))
			for i := range lines {
				var a, b string
				if i < len(left) {
					a = left[i]
				}
				if i < len(right) {
					b = right[i]
				}
				lines[i] = padTo(a, 36) + b
			}
			w = 76
		}
		lines = lines[:min(len(lines), max(maxH-2, 0))]
		return box(boldSt.Render(" Keys "), lines, w, len(lines)+2, cBlue)
	}

	// Menus: actions, profiles, regions.
	rows := m.rowsOf(s)
	s.cursor = max(0, min(s.cursor, len(rows)-1))
	w := min(m.w-4, 56)
	h := max(min(len(rows), maxH-4), 1)
	start := max(0, min(s.cursor-h/2, len(rows)-h))
	var lines []string
	for i := start; i < min(len(rows), start+h); i++ {
		label, icon, color := clean(rows[i].cells[0]), "", cCyan
		if s.kind == "actions" {
			n := slices.IndexFunc(s.acts, func(a action) bool { return a.name == rows[i].id })
			ic, c := actionStyle(s.acts[n])
			icon, color = ic+" ", c
		}
		key := "  "
		if i < 9 {
			key = fmt.Sprintf("%d ", i+1)
		}
		if i == s.cursor {
			lines = append(lines, curSt.Render(padTo("▶ "+icon+label, w-4)))
		} else {
			lines = append(lines, dimSt.Render(key)+fg(color).Render(icon)+label)
		}
	}
	if len(rows) == 0 {
		lines = []string{dimSt.Render("nothing matches")}
	}
	if s.kind == "actions" {
		lines = append(lines, "", fg(cGreen).Render("◉ view ")+fg(cOrange).Render("◆ change ")+fg(cPink).Render("❯ session ")+fg(cPurple).Render("… type ")+fg(cRed).Render("✗ destroy"))
	}
	title := boldSt.Render(" " + ansi.Truncate(clean(s.title), w-12, "…") + " ")
	if s.filter != "" {
		title += chip(cGreen).Render(" /" + s.filter + " ")
	}
	return box(title, lines, w, len(lines)+2, cCyan)
}
