package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// ATUI_LIVE=<profile> go test -run Live -v
// Read-only sweep of a real account: every list, its first item's details,
// drill-down, logs, metrics and view actions. Prints counts and errors only.
func TestLive(t *testing.T) {
	profile := os.Getenv("ATUI_LIVE")
	if profile == "" {
		t.Skip("set ATUI_LIVE=<profile>")
	}
	cfg, err := loadAWS(context.Background(), profile, os.Getenv("ATUI_REGION"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), profileKey{}, profile)

	var mu sync.Mutex
	var report []string
	note := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		report = append(report, fmt.Sprintf(format, a...))
	}
	call := func(what string, f func(context.Context) error) {
		c, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		if err := f(c); err != nil {
			msg := strings.Join(strings.Fields(err.Error()), " ")
			note("FAIL %s: %.260s", what, msg)
		}
	}
	// Only plainly read-only commands, and nothing that prints a secret.
	readOnly := func(a action) bool {
		if !a.safe || a.prompt || a.interactive || a.input != "" || a.template != nil || len(a.args) < 2 {
			return false
		}
		line := strings.Join(a.args, " ")
		verb, _, _ := strings.Cut(a.args[1], "-")
		return slices.Contains([]string{"describe", "get", "list"}, verb) &&
			!strings.Contains(line, "secret-value") && !strings.Contains(line, "get-parameter") && !strings.Contains(line, "password")
	}
	var walk func(name string, s service, depth int)
	walk = func(name string, s service, depth int) {
		var tbl table
		var listErr error
		call(name+" list", func(c context.Context) error {
			tbl, listErr = s.list(c, cfg)
			return listErr
		})
		if listErr != nil {
			return
		}
		note("ok   %s: %d", name, len(tbl.rows))
		for _, r := range tbl.rows {
			if len(r.cells) != len(tbl.cols) {
				note("FAIL %s: row has %d cells for %d columns", name, len(r.cells), len(tbl.cols))
				break
			}
		}
		for i, c := range tbl.cols {
			if len(tbl.rows) > 0 && !slices.ContainsFunc(tbl.rows, func(r row) bool { return i < len(r.cells) && r.cells[i] != "" && r.cells[i] != "-" }) {
				note("note %s: column %q empty in every row", name, c)
			}
		}
		if len(tbl.rows) == 0 {
			return
		}
		r := tbl.rows[0]
		if r.detail != nil {
			call(name+" details", func(c context.Context) error { _, err := r.detail(c, cfg); return err })
		}
		if r.logs != "" {
			call(name+" logs", func(c context.Context) error { _, err := fetchLogs(c, cfg, r.logs, time.Hour, ""); return err })
		}
		if r.metrics != nil {
			call(name+" metrics", func(c context.Context) error {
				_, _, err := fetchMetrics(c, cfg, *r.metrics, time.Hour)
				return err
			})
		}
		for _, a := range actionsFor(r) {
			if readOnly(a) {
				call(name+" action "+a.name, func(c context.Context) error {
					cmd := exec.CommandContext(c, "aws", expand(a.args, r.id, "")...)
					cmd.Env = cliEnv(os.Environ(), profile, cfg.Region, r.id)
					_, err := run(cmd)
					return err
				})
			}
		}
		if r.child != nil && depth < 2 {
			walk(name+" > child", *r.child, depth+1)
		}
	}

	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for _, cat := range categories {
		for _, id := range cat.ids {
			s, ok := serviceByID(id)
			if !ok || id == "types" || id == "costs" { // costs bills each request
				continue
			}
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				walk(id, s, 0)
			}()
		}
	}
	wg.Wait()
	call("all resource types", func(c context.Context) error {
		names, err := listTypes(c, cfg)
		note("ok   types: %d", len(names))
		return err
	})
	// Lambda "Edit code" up to the editor: download and find the handler. Uploads nothing.
	if s, ok := serviceByID("lambda"); ok {
		if tbl, err := s.list(ctx, cfg); err == nil {
			for _, r := range tbl.rows {
				call("edit code "+r.cells[1], func(c context.Context) error {
					src, err := editCodeAction(r.id).template(c, cfg)
					if err == nil {
						note("ok   edit code %s: %d bytes of source", r.cells[1], len(src))
					}
					return err
				})
			}
		}
	}
	// The object browser, on the first bucket that has something in it.
	if s, ok := serviceByID("AWS::S3::Bucket"); ok {
		if tbl, err := s.list(ctx, cfg); err == nil {
			for _, b := range tbl.rows {
				inside, err := b.child.list(ctx, cfg)
				if err != nil {
					note("FAIL bucket browse: %.200s", strings.Join(strings.Fields(err.Error()), " "))
					continue
				}
				if len(inside.rows) == 0 {
					continue
				}
				folders := 0
				for _, r := range inside.rows {
					if r.child != nil {
						folders++
						if folders == 1 {
							walk("s3 folder", *r.child, 2)
						}
					}
				}
				note("ok   s3 bucket: %d entries, %d folders", len(inside.rows), folders)
				break
			}
		}
	}
	// Every tab of the first item of every list. Loading only.
	m := newModel(&Settings{Profile: profile, path: t.TempDir() + "/s.json"})
	drive := func(what string, cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		if msg, ok := cmd().(loadedMsg); ok {
			m.Update(msg)
			if msg.err != nil {
				note("FAIL %s: %.220s", what, strings.Join(strings.Fields(msg.err.Error()), " "))
			}
			for _, f := range msg.facts {
				if strings.HasPrefix(f[0], "Could not") {
					note("FAIL %s: %s %.200s", what, f[0], f[1])
				}
			}
		}
	}
	for _, cat := range categories {
		for _, id := range cat.ids {
			svc, ok := serviceByID(id)
			if !ok || id == "costs" {
				continue
			}
			tbl, err := svc.list(ctx, cfg)
			if err != nil || len(tbl.rows) == 0 {
				continue
			}
			m.stack = m.stack[:1]
			m.push(&screen{kind: "list", service: id, table: tbl})
			drive(id+" Overview", m.openResource(tbl.rows[0]))
			tabs := m.top().tabs
			for i, name := range tabs.names {
				if i == 0 || name == "Messages" { // receiving is not read-only
					continue
				}
				drive(id+" tab "+name, m.switchTab(i))
			}
			note("tabs %s: %s", id, strings.Join(tabs.names, ", "))
			links := 0
			for _, r := range tabs.screens[0].table.rows {
				if r.group == "Related" {
					links++
					if links == 1 { // follow one link per resource
						m.switchTab(0)
						drive(id+" link "+r.id, r.open(m))
					}
				}
			}
			note("links %s: %d", id, links)
			// The edit form: schema and current values. Nothing is saved.
			if r := tbl.rows[0]; strings.HasPrefix(r.typ, "AWS::") {
				m.stack = m.stack[:1]
				drive(id+" edit form", m.resourceForm(r.typ, r.id))
				if m.top().err == nil {
					note("form %s: %d fields", id, len(m.top().table.rows)-2)
				}
			}
		}
	}
	// Search everything, search a log group, query it, and (if asked) costs.
	m.stack = m.stack[:1]
	drive("find", m.find("a"))
	note("find: %d matches", len(m.top().table.rows))
	if tbl, err := listLogGroups(ctx, cfg); err == nil {
		for _, g := range tbl.rows {
			if !strings.HasPrefix(g.id, "/aws/lambda/") {
				continue
			}
			call("log search", func(c context.Context) error { _, err := fetchLogs(c, cfg, g.id, 24*time.Hour, "REPORT"); return err })
			q := insights(g.id, func() time.Duration { return time.Hour })
			q.preview("", "")
			call("insights", func(c context.Context) error {
				out, err := q.sdk(c, cfg, "", insightSamples[0].body)
				note("insights: %.40s", strings.Split(out, "\n")[0])
				return err
			})
			break
		}
	}
	call("search labels", func(c context.Context) error {
		totals, err := searchTotals(c, cfg, `SEARCH('{AWS/Lambda,FunctionName} MetricName="Invocations"', 'Sum', 86400)`)
		for name := range totals {
			note("label: %s", name)
		}
		return err
	})
	call("health", func(c context.Context) error {
		tbl, err := listHealth(c, cfg)
		kinds := map[string]int{}
		for _, r := range tbl.rows {
			kinds[r.cells[0]]++
			if r.cells[0] == "Could not check" {
				note("FAIL health could not check: %s", r.cells[1])
			}
		}
		note("health: %v", kinds)
		return err
	})
	m.stack = m.stack[:1]
	m.push(&screen{kind: "list", service: "ec2", table: table{cols: []string{"Name"}}})
	drive("all regions", m.allRegions())
	for _, r := range m.top().table.rows {
		note("all regions ec2: %s", r.cells[1])
	}
	note("all regions ec2: %d rows", len(m.top().table.rows))
	if os.Getenv("ATUI_COSTS") != "" {
		call("costs", func(c context.Context) error {
			tbl, err := listCosts(c, cfg)
			note("costs: %d rows", len(tbl.rows))
			return err
		})
	}
	// The items screen, on the first table that has something in it.
	if s, ok := serviceByID("AWS::DynamoDB::Table"); ok {
		if tbl, err := s.list(ctx, cfg); err == nil {
			for _, r := range tbl.rows {
				m.stack = m.stack[:1]
				msg := m.itemsPanel(r, "")().(loadedMsg)
				if msg.err != nil {
					note("FAIL items: %.200s", msg.err)
				} else if n := len(msg.table.rows); n > 0 {
					note("ok   items panel on a non-empty table: %d rows, %d columns", n, len(msg.table.cols))
					break
				}
			}
		}
	}
	slices.Sort(report)
	t.Logf("region %s\n%s", cfg.Region, strings.Join(report, "\n"))
}
