package main

// Search across services, costs, log queries, acting on several rows at once
// and auto-refresh.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
)

// ---- search every service ----

func (m *model) find(text string) tea.Cmd {
	needle := strings.ToLower(text)
	return m.push(&screen{title: "Find " + text, kind: "panel", load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
		type hit struct {
			service string
			r       row
		}
		var (
			mu     sync.Mutex
			wg     sync.WaitGroup
			hits   []hit
			failed []string
		)
		slots := make(chan struct{}, 8)
		for _, c := range categories {
			for _, id := range c.ids {
				svc, ok := serviceByID(id)
				if !ok || id == "costs" || id == "health" { // neither names new resources
					continue
				}
				wg.Add(1)
				slots <- struct{}{}
				go func() {
					defer func() { <-slots; wg.Done() }()
					t, err := svc.list(ctx, cfg)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						failed = append(failed, svc.name)
					}
					for _, r := range t.rows {
						if strings.Contains(strings.ToLower(r.id+" "+strings.Join(r.cells, " ")), needle) {
							hits = append(hits, hit{svc.name, r})
						}
					}
				}()
			}
		}
		wg.Wait()
		slices.SortFunc(hits, func(a, b hit) int { return cmp.Or(cmp.Compare(a.service, b.service), cmp.Compare(a.r.id, b.r.id)) })
		t := table{cols: []string{"Service", "Name", "Details"}}
		for _, h := range hits {
			r := h.r
			open := func(m *model) tea.Cmd { return m.openResource(r) }
			if r.typ == "" && r.child != nil {
				open = func(m *model) tea.Cmd { return m.pushList(*r.child) }
			}
			t.rows = append(t.rows, row{id: r.id, open: open, cells: []string{h.service, r.cells[0], strings.Join(r.cells[1:], "  ")}})
		}
		if len(failed) > 0 {
			slices.Sort(failed)
			t.rows = append(t.rows, row{id: "failed", cells: []string{"(not searched)", strings.Join(failed, ", "), "no access, or not available here"}})
		}
		return result{table: t}, nil
	}})
}

// ---- costs ----

type costPage struct {
	ResultsByTime []struct {
		TimePeriod struct{ Start string }
		Groups     []struct {
			Keys    []string
			Metrics struct{ UnblendedCost struct{ Amount string } }
		}
	}
}

// costRows turns monthly groups into one row per key, dearest this month first.
func costRows(page costPage, column string) table {
	months := len(page.ResultsByTime)
	by := map[string][]float64{}
	total := make([]float64, months)
	for i, p := range page.ResultsByTime {
		for _, g := range p.Groups {
			v, _ := strconv.ParseFloat(g.Metrics.UnblendedCost.Amount, 64)
			name := strings.Join(g.Keys, " ")
			if by[name] == nil {
				by[name] = make([]float64, months)
			}
			by[name][i] += v
			total[i] += v
		}
	}
	t := table{cols: []string{column, "This month", "Last month", "Trend"}}
	add := func(name string, v []float64) {
		last := 0.0
		if months > 1 {
			last = v[months-2]
		}
		t.rows = append(t.rows, row{id: name, cells: []string{name, fmt.Sprintf("$%.2f", v[months-1]), fmt.Sprintf("$%.2f", last), bars(v, months, 1)[0]}})
	}
	if months == 0 {
		return t
	}
	names := []string{}
	for name := range by {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b][months-1], by[a][months-1]), cmp.Compare(a, b))
	})
	add("Total", total)
	for _, n := range names {
		add(n, by[n])
	}
	return t
}

// costs asks Cost Explorer for six months. AWS charges about $0.01 per request.
func costs(ctx context.Context, cfg aws.Config, groupBy, column string, extra ...string) (table, error) {
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month()-5, 1, 0, 0, 0, 0, time.UTC)
	args := append([]string{"ce", "get-cost-and-usage", "--time-period", "Start=" + start.Format("2006-01-02") + ",End=" + now.AddDate(0, 0, 1).Format("2006-01-02"),
		"--granularity", "MONTHLY", "--metrics", "UnblendedCost", "--group-by", "Type=DIMENSION,Key=" + groupBy}, extra...)
	var page costPage
	if err := awsJSON(ctx, cfg, &page, args...); err != nil {
		return table{}, err
	}
	return costRows(page, column), nil
}

func listCosts(ctx context.Context, cfg aws.Config) (table, error) {
	t, err := costs(ctx, cfg, "SERVICE", "Service")
	for i, r := range t.rows {
		if r.id != "Total" {
			t.rows[i].child = &service{id: "child:cost:" + r.id, name: "Cost · " + r.id, list: costUsage(r.id)}
		}
	}
	return t, err
}

func costUsage(name string) func(context.Context, aws.Config) (table, error) {
	return func(ctx context.Context, cfg aws.Config) (table, error) {
		filter := toJSON(map[string]any{"Dimensions": map[string]any{"Key": "SERVICE", "Values": []string{name}}})
		return costs(ctx, cfg, "USAGE_TYPE", "Usage type", "--filter", filter)
	}
}

// ---- CloudWatch Logs Insights ----

var insightSamples = []sample{
	{"Latest lines", "fields @timestamp, @message\n| sort @timestamp desc\n| limit 50"},
	{"Errors", "fields @timestamp, @message\n| filter @message like /(?i)error|exception/\n| sort @timestamp desc\n| limit 50"},
	{"Count per 5 minutes", "stats count(*) by bin(5m)"},
	{"Lambda slowest runs", "filter @type = \"REPORT\"\n| sort @duration desc\n| fields @timestamp, @duration, @maxMemoryUsed\n| limit 20"},
}

func insights(group string, window func() time.Duration) action {
	var back time.Duration
	return action{
		name: "Run query",
		preview: func(_, input string) (string, error) {
			back = window()
			return "Over the last " + short(back) + " of " + group + " (AWS charges by data scanned):\n\n" + input, nil
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, query string) (string, error) {
			now := time.Now()
			var id string
			err := awsJSON(ctx, cfg, &id, "logs", "start-query", "--log-group-name", group, "--start-time", fmt.Sprint(now.Add(-back).Unix()),
				"--end-time", fmt.Sprint(now.Unix()), "--query-string", query, "--query", "queryId")
			if err != nil {
				return "", err
			}
			for {
				select {
				case <-ctx.Done():
					return "", errors.New("the query did not finish in time; narrow the range with [")
				case <-time.After(time.Second):
				}
				var out struct {
					Status  string
					Results [][]struct{ Field, Value string }
				}
				if err := awsJSON(ctx, cfg, &out, "logs", "get-query-results", "--query-id", id); err != nil {
					return "", err
				}
				if out.Status == "Running" || out.Status == "Scheduled" {
					continue
				}
				text := fmt.Sprintf("%s: %d rows\n\n", out.Status, len(out.Results))
				for _, fields := range out.Results {
					var parts []string
					for _, f := range fields {
						if f.Field != "@ptr" {
							parts = append(parts, strings.TrimSpace(f.Value))
						}
					}
					text += strings.Join(parts, "  ") + "\n"
				}
				return text, nil
			}
		},
	}
}

// searchLogs reloads a log screen with a CloudWatch filter pattern.
func (m *model) searchLogs(s *screen) tea.Cmd {
	return m.ask("Search CloudWatch for (filter pattern, empty = everything)", s.pattern, func(m *model, pattern string) tea.Cmd {
		group := s.item.logs
		s.pattern, s.cursor = pattern, 0
		s.title = "Logs " + group
		if pattern != "" {
			s.title += " ⌕ " + pattern
		}
		s.load = func(ctx context.Context, cfg aws.Config, w time.Duration) (result, error) {
			text, err := fetchLogs(ctx, cfg, group, w, pattern)
			return result{text: text}, err
		}
		return m.fetch(s)
	})
}

// ---- several rows at once ----

// bulk is the actions that can run unattended on every marked row.
func bulk(items []row) []action {
	var out []action
	for _, a := range actionsFor(items[0]) {
		if a.prompt || a.interactive || a.input != "" || a.args == nil && a.name != "Delete" || a.template != nil {
			continue
		}
		name := a.name
		var ids []string
		for _, r := range items {
			ids = append(ids, r.id)
		}
		out = append(out, action{name: name, safe: a.safe, danger: a.danger || name == "Delete",
			preview: func(_, _ string) (string, error) {
				return name + " on " + fmt.Sprint(len(ids)) + " items:\n  " + strings.Join(ids, "\n  "), nil
			},
			sdk: func(ctx context.Context, cfg aws.Config, _, _ string) (string, error) {
				profile, _ := ctx.Value(profileKey{}).(string)
				var out strings.Builder
				failed := 0
				for _, r := range items {
					acts := actionsFor(r)
					i := slices.IndexFunc(acts, func(a action) bool { return a.name == name })
					text, err := "", errors.New("this item has no such action")
					switch {
					case i < 0:
					case acts[i].sdk != nil:
						text, err = acts[i].sdk(ctx, cfg, "", "")
					default:
						text, err = runAWS(ctx, profile, cfg.Region, expand(acts[i].args, r.id, "")...)
					}
					if err != nil {
						failed++
						text = "ERROR: " + err.Error()
					}
					fmt.Fprintf(&out, "── %s ──\n%s\n\n", r.id, strings.TrimSpace(text))
				}
				return fmt.Sprintf("%d of %d succeeded\n\n%s", len(items)-failed, len(items), out.String()), nil
			}})
	}
	return out
}

func (m *model) marked(s *screen) []row {
	var out []row
	for _, r := range m.rowsOf(s) {
		if s.marks[r.id] {
			out = append(out, r)
		}
	}
	return out
}

// ---- auto-refresh ----

type watchMsg int

func (m *model) watchTick() tea.Cmd {
	gen := m.watchGen
	return tea.Tick(10*time.Second, func(time.Time) tea.Msg { return watchMsg(gen) })
}

// watchable screens are cheap and harmless to reload; code downloads, queue
// receives and billed cost queries are not.
func watchable(s *screen) bool {
	if s.loading || s.load == nil || s.service == "costs" || strings.HasPrefix(s.service, "child:cost:") {
		return false
	}
	return s.kind == "list" || s.kind == "resource" || s.kind == "text" && s.windowed
}
