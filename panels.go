package main

// The hands-on screens. A resource page lists what you can do with one thing; a
// panel is a list you work in: enter opens or runs, e edits, x removes, n adds.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	tea "github.com/charmbracelet/bubbletea"
)

type keyFunc = func(*model) tea.Cmd

type textMsg struct {
	origin *screen
	text   string
	err    error
	then   func(*model, string) tea.Cmd
}

// ---- building blocks ----

// panel is a working list filled from AWS.
func (m *model) panel(title string, item row, load func(context.Context, aws.Config) (table, error), add keyFunc) tea.Cmd {
	return m.push(&screen{title: title, kind: "panel", item: &item, add: add,
		load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
			t, err := load(ctx, cfg)
			return result{table: t}, err
		}})
}

// ask takes one value in a box; ctrl+e moves it to the editor.
func (m *model) ask(title, value string, then func(*model, string) tea.Cmd) tea.Cmd {
	return m.push(&screen{title: title, kind: "input", text: value, submit: then})
}

// editText opens text in $EDITOR and passes on what was saved.
func (m *model) editText(text string, then func(*model, string) tea.Cmd) tea.Cmd {
	cmd, read, err := editorCommand(text)
	if err != nil {
		m.status = err.Error()
		return nil
	}
	origin := m.top()
	return tea.ExecProcess(cmd, func(runErr error) tea.Msg {
		out, err := read(runErr)
		return textMsg{origin, out, err, then}
	})
}

func (m *model) showText(title, text string) tea.Cmd {
	return m.push(&screen{title: title, kind: "text", load: func(context.Context, aws.Config, time.Duration) (result, error) {
		return result{text: text}, nil
	}})
}

// change runs an action through the usual confirmation.
func (m *model) change(item row, a action, input string) tea.Cmd {
	return m.confirm(pending{a: a, item: item, input: input})
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// ---- resource page ----

// facts are the readable top of a resource page: the simple properties.
func facts(doc string) [][2]string {
	var m map[string]any
	if json.Unmarshal([]byte(doc), &m) != nil {
		return nil
	}
	var out [][2]string
	add := func(k string, v any) {
		switch v.(type) {
		case string, float64, bool:
			if text := cell(v); text != "" {
				out = append(out, [2]string{k, oneLine(text)})
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if sub, ok := m[k].(map[string]any); ok {
			for _, k2 := range slices.Sorted(maps.Keys(sub)) {
				add(k+"."+k2, sub[k2])
			}
		}
		add(k, m[k])
	}
	return out
}

// workPanels are the hands-on tabs a type has beyond one-shot actions, extra
// menu entries for its overview, and the actions those replace.
func workPanels(r row) (tabs, extra []row, replaced []string) {
	add := func(name string, open keyFunc) {
		tabs = append(tabs, row{id: name, open: open})
	}
	switch r.typ {
	case "AWS::Lambda::Function":
		add("Test", func(m *model) tea.Cmd { return m.testPanel("Test "+r.id, r, invokeAction(r.id), lambdaEvents) })
		add("Code", func(m *model) tea.Cmd { return m.codePanel(r) })
		add("Settings", func(m *model) tea.Cmd { return m.lambdaSettings(r) })
		add("Environment", func(m *model) tea.Cmd { return m.envPanel(r) })
		replaced = []string{"Invoke", "Edit code", "Set memory (MB)", "Set timeout (seconds)"}
	case "AWS::StepFunctions::StateMachine":
		add("Test", func(m *model) tea.Cmd {
			return m.testPanel("Start "+r.id, r, cli("Start execution", "stepfunctions", "start-execution", "--state-machine-arn", "$ID", "--input", "$INPUT"), []sample{{"Empty", "{}"}})
		})
		replaced = []string{"Start execution"}
	case "AWS::SNS::Topic":
		add("Publish", func(m *model) tea.Cmd {
			return m.testPanel("Publish "+r.id, r, cli("Publish", "sns", "publish", "--topic-arn", "$ID", "--message", "$INPUT"), []sample{{"Text", "hello"}, {"JSON", "{\n  \"hello\": \"world\"\n}"}})
		})
		replaced = []string{"Publish"}
	case "AWS::SQS::Queue":
		add("Send", func(m *model) tea.Cmd {
			return m.testPanel("Send to "+r.id, r, cli("Send message", "sqs", "send-message", "--queue-url", "$ID", "--message-body", "$INPUT"), []sample{{"Text", "hello"}, {"JSON", "{\n  \"hello\": \"world\"\n}"}})
		})
		add("Messages", func(m *model) tea.Cmd { return m.queuePanel(r) })
		replaced = []string{"Send message", "Receive messages"}
	case "AWS::DynamoDB::Table":
		add("Items", func(m *model) tea.Cmd { return m.itemsPanel(r, "") })
		extra = append(extra, row{id: "Find by partition key", group: "Work with it", cells: []string{"Find by partition key"}, open: func(m *model) tea.Cmd {
			return m.ask("Partition key value", "", func(m *model, v string) tea.Cmd { return m.itemsPanel(r, v) })
		}})
		replaced = []string{"Scan 25 items", "Get item", "Put item", "Delete item"}
	case "AWS::EC2::Instance":
		add("Run", func(m *model) tea.Cmd { return m.testPanel("Run on "+r.id, r, ssmRun(r.id), shellSamples) })
		add("Tags", func(m *model) tea.Cmd { return m.tagPanel(r) })
		replaced = []string{"Run a shell command (SSM)", "Add tag"}
	}
	return tabs, extra, replaced
}

// overview is a resource's first tab: facts, recent metrics and what you can do.
func (m *model) overview(r row, extra []row, replaced []string) tea.Cmd {
	menu := slices.Clone(extra)
	add := func(group, name string, a *action, open keyFunc) {
		menu = append(menu, row{id: name, group: group, cells: []string{name}, open: open, act: a})
	}
	var danger []action
	for _, a := range actionsFor(r) {
		switch {
		case slices.Contains(replaced, a.name):
		case a.danger || a.name == "Delete":
			danger = append(danger, a)
		default:
			add("Actions", a.name, &a, func(m *model) tea.Cmd { return m.start(a, r) })
		}
	}
	if r.detail != nil {
		add("Details", "Everything as JSON", nil, func(m *model) tea.Cmd {
			return m.push(&screen{title: r.id + " JSON", kind: "text", item: &r,
				load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
					text, err := r.detail(ctx, cfg)
					return result{text: text}, err
				}})
		})
	}
	for _, a := range danger {
		add("Danger", a.name, &a, func(m *model) tea.Cmd { return m.start(a, r) })
	}
	return m.push(&screen{title: r.id, kind: "resource", item: &r, windowed: r.metrics != nil,
		load: func(ctx context.Context, cfg aws.Config, w time.Duration) (result, error) {
			res := result{table: table{cols: []string{"Do"}, rows: menu}}
			// A failed lookup must not take the menu away.
			if r.detail != nil {
				if doc, err := r.detail(ctx, cfg); err != nil {
					res.facts = [][2]string{{"Could not load details", oneLine(err.Error())}}
				} else {
					res.facts = facts(doc)
					var links []row
					for _, l := range references(doc, cfg.Region, r.id) {
						links = append(links, row{id: l.typ + " " + l.id, group: "Related", cells: []string{kindName(l.typ) + ": " + shortName(l.id)},
							open: func(m *model) tea.Cmd { return m.openResource(linkRow(l.typ, l.id)) }})
					}
					// Related things come first: they are where you go next.
					res.table.rows = slices.Concat(menu[:len(extra)], links, menu[len(extra):])
				}
			}
			if r.metrics != nil {
				if _, charts, err := fetchMetrics(ctx, cfg, *r.metrics, w); err != nil {
					res.facts = append([][2]string{{"Could not load metrics", oneLine(err.Error())}}, res.facts...)
				} else {
					res.charts = charts
				}
			}
			return res, nil
		}})
}

// ---- saved inputs: test events, messages, scripts ----

type sample struct{ name, body string }

var lambdaEvents = []sample{
	{"Empty", "{}"},
	{"HTTP request", `{
  "version": "2.0",
  "rawPath": "/",
  "requestContext": {"http": {"method": "GET", "path": "/"}},
  "queryStringParameters": {},
  "headers": {"content-type": "application/json"},
  "body": ""
}`},
	{"SQS message", `{"Records": [{"messageId": "1", "body": "{}", "eventSource": "aws:sqs"}]}`},
	{"S3 upload", `{"Records": [{"eventSource": "aws:s3", "eventName": "ObjectCreated:Put", "s3": {"bucket": {"name": "my-bucket"}, "object": {"key": "file.txt"}}}]}`},
	{"SNS notification", `{"Records": [{"EventSource": "aws:sns", "Sns": {"Subject": "test", "Message": "hello"}}]}`},
	{"Schedule", `{"source": "aws.events", "detail-type": "Scheduled Event", "detail": {}}`},
}

var shellSamples = []sample{
	{"Disk and memory", "df -h\nfree -h"},
	{"Busiest processes", "ps aux --sort=-%cpu | head -15"},
	{"Recent system errors", "journalctl -p err -n 50 --no-pager"},
}

func (m *model) saveInput(key, name, body string) {
	if m.set.Saved == nil {
		m.set.Saved = map[string]map[string]string{}
	}
	if m.set.Saved[key] == nil {
		m.set.Saved[key] = map[string]string{}
	}
	m.set.Saved[key][name] = body
	m.save()
}

// testPanel runs something with an input you can keep and reuse.
func (m *model) testPanel(title string, item row, run action, samples []sample) tea.Cmd {
	key := item.typ + "|" + item.id
	runWith := func(body string) keyFunc { return func(m *model) tea.Cmd { return m.change(item, run, body) } }
	editAs := func(m *model, name, body string) tea.Cmd {
		return m.editText(body, func(m *model, out string) tea.Cmd {
			if out != "" {
				m.saveInput(key, name, out)
				m.status = "saved " + name + " — enter runs it"
			}
			m.rebuild()
			return nil
		})
	}
	newFrom := func(body string) keyFunc {
		return func(m *model) tea.Cmd {
			return m.ask("Name for this input", "", func(m *model, name string) tea.Cmd {
				if name = strings.TrimSpace(name); name == "" {
					return nil
				}
				return editAs(m, name, body)
			})
		}
	}
	build := func() table {
		t := table{cols: []string{"Name", "Input"}}
		for _, name := range slices.Sorted(maps.Keys(m.set.Saved[key])) {
			body := m.set.Saved[key][name]
			t.rows = append(t.rows, row{id: name, cells: []string{"▶ " + name, oneLine(body)},
				open: runWith(body),
				edit: func(m *model) tea.Cmd { return editAs(m, name, body) },
				remove: func(m *model) tea.Cmd {
					delete(m.set.Saved[key], name)
					m.save()
					m.rebuild()
					m.status = "removed saved input " + name
					return nil
				}})
		}
		t.rows = append(t.rows, row{id: "once", cells: []string{"✎ Write one and run it", "not saved"},
			open: func(m *model) tea.Cmd {
				return m.editText("", func(m *model, out string) tea.Cmd {
					if out == "" {
						return nil
					}
					return m.change(item, run, out)
				})
			}})
		for _, s := range samples {
			t.rows = append(t.rows, row{id: "new:" + s.name, cells: []string{"+ Save new: " + s.name, oneLine(s.body)}, open: newFrom(s.body)})
		}
		return t
	}
	m.filtering = false
	m.stack = append(m.stack, &screen{title: title, kind: "panel", item: &item, table: build(), build: build, add: newFrom("{}")})
	return nil
}

func (m *model) rebuild() {
	if s := m.top(); s.build != nil {
		s.table = s.build()
	}
}

// ---- Lambda ----

var reportLine = regexp.MustCompile(`Duration: ([\d.]+ ms)\s+Billed Duration: (\d+ ms)\s+Memory Size: (\d+ MB)\s+Max Memory Used: (\d+ MB)`)

func invokeReport(status int32, fnErr string, payload []byte, logs string, took time.Duration) string {
	verdict := "✔ SUCCEEDED"
	if fnErr != "" {
		verdict = "ERROR: the function failed (" + fnErr + ")"
	}
	out := fmt.Sprintf("%s    status %d    round trip %s\n", verdict, status, took.Round(time.Millisecond))
	if r := reportLine.FindStringSubmatch(logs); r != nil {
		out += fmt.Sprintf("duration %s    billed %s    memory %s of %s\n", r[1], r[2], r[4], r[3])
	}
	body := string(payload)
	var pretty bytes.Buffer
	if json.Indent(&pretty, payload, "", "  ") == nil {
		body = pretty.String()
	}
	return out + "\n── Response ──\n" + body + "\n\n── Log (last 4 KB) ──\n" + logs
}

func invokeAction(name string) action {
	return action{
		name: "Invoke",
		preview: func(_, input string) (string, error) {
			if !json.Valid([]byte(input)) {
				return "", errors.New("the event is not valid JSON")
			}
			return "Event:\n" + input, nil
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			start := time.Now()
			out, err := lambda.NewFromConfig(cfg).Invoke(ctx,
				&lambda.InvokeInput{FunctionName: &name, Payload: []byte(input), LogType: lambdatypes.LogTypeTail},
				func(o *lambda.Options) { o.RetryMaxAttempts = 1 }) // never run it twice
			if err != nil {
				return "", err
			}
			logs, _ := base64.StdEncoding.DecodeString(aws.ToString(out.LogResult))
			return invokeReport(out.StatusCode, aws.ToString(out.FunctionError), out.Payload, string(logs), time.Since(start)), nil
		},
	}
}

// uploadAction changes one file of the deployed package. nil content deletes it.
func uploadAction(fn string, archive []byte, revision, file, original string, content *string) action {
	return action{
		name: "Upload code",
		preview: func(_, _ string) (string, error) {
			switch {
			case content == nil:
				return "Delete " + file + " and upload the package", nil
			case original == "":
				return "Add " + file + "\n\n" + *content, nil
			}
			d, err := lineDiff(original, *content)
			return "Upload new " + file + "\n\n" + d, err
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, _ string) (string, error) {
			updated, err := rewriteZip(archive, file, content, true)
			if err != nil {
				return "", err
			}
			_, err = lambda.NewFromConfig(cfg).UpdateFunctionCode(ctx, &lambda.UpdateFunctionCodeInput{
				FunctionName: &fn, ZipFile: updated, RevisionId: &revision,
			})
			if err != nil {
				return "", err
			}
			return "Uploaded " + file + " to " + fn + ".\n\nGo back and use Test to try it.", nil
		},
	}
}

func dependency(file string) bool {
	return strings.Contains(file, "node_modules/") || strings.Contains(file, "site-packages/") || strings.Contains(file, "vendor/")
}

func (m *model) codePanel(r row) tea.Cmd {
	var archive []byte
	var revision string
	upload := func(m *model, file, original string, content *string) tea.Cmd {
		return m.change(r, uploadAction(r.id, archive, revision, file, original, content), "")
	}
	load := func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"File", "Size", ""}}
		code, err := fetchCode(ctx, cfg, r.id)
		if err != nil {
			return t, err
		}
		archive, revision = code.archive, code.revision
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return t, err
		}
		var names []string
		for _, f := range zr.File {
			names = append(names, path.Clean(f.Name))
		}
		handler, _ := handlerFile(names, code.handler)
		rank := func(name string) int {
			switch {
			case name == handler:
				return 0
			case dependency(name):
				return 2
			}
			return 1
		}
		files := slices.DeleteFunc(slices.Clone(zr.File), func(f *zip.File) bool { return f.FileInfo().IsDir() })
		slices.SortFunc(files, func(a, b *zip.File) int {
			return cmp.Or(cmp.Compare(rank(a.Name), rank(b.Name)), cmp.Compare(a.Name, b.Name))
		})
		for _, f := range files {
			name, mark := f.Name, ""
			if name == handler {
				mark = "← handler"
			}
			read := func(m *model) (string, bool) {
				text, err := readEntry(archive, name)
				if err == nil && !utf8.ValidString(text) {
					err = errors.New(name + " is not a text file")
				}
				if err != nil {
					m.status = "could not open: " + err.Error()
					return "", false
				}
				return text, true
			}
			t.rows = append(t.rows, row{id: name, cells: []string{name, size(float64(f.UncompressedSize64)), mark},
				open: func(m *model) tea.Cmd {
					if text, ok := read(m); ok {
						return m.showText(name, text)
					}
					return nil
				},
				edit: func(m *model) tea.Cmd {
					text, ok := read(m)
					if !ok {
						return nil
					}
					return m.editText(text, func(m *model, out string) tea.Cmd {
						if out == strings.TrimSpace(text) {
							m.status = "nothing changed"
							return nil
						}
						out += "\n"
						return upload(m, name, text, &out)
					})
				},
				remove: func(m *model) tea.Cmd { return upload(m, name, "", nil) },
			})
		}
		return t, nil
	}
	return m.panel("Code "+r.id, r, load, func(m *model) tea.Cmd {
		return m.ask("New file path", "", func(m *model, name string) tea.Cmd {
			name = path.Clean(strings.TrimSpace(name))
			if name == "." || path.IsAbs(name) || strings.HasPrefix(name, "..") || len(archive) == 0 {
				return nil
			}
			if _, err := readEntry(archive, name); err == nil {
				m.status = "could not add: " + name + " already exists (e edits it)"
				return nil
			}
			return m.editText("", func(m *model, out string) tea.Cmd {
				if out == "" {
					return nil
				}
				out += "\n"
				return upload(m, name, "", &out)
			})
		})
	})
}

func functionConfig(ctx context.Context, cfg aws.Config, name string) (*lambda.GetFunctionConfigurationOutput, error) {
	return lambda.NewFromConfig(cfg).GetFunctionConfiguration(ctx, &lambda.GetFunctionConfigurationInput{FunctionName: &name})
}

func (m *model) lambdaSettings(r row) tea.Cmd {
	return m.panel("Settings "+r.id, r, func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Setting", "Value"}}
		c, err := functionConfig(ctx, cfg, r.id)
		if err != nil {
			return t, err
		}
		var disk int32
		if c.EphemeralStorage != nil {
			disk = aws.ToInt32(c.EphemeralStorage.Size)
		}
		for _, s := range []struct{ name, value, flag, prefix string }{
			{"Memory (MB)", fmt.Sprint(aws.ToInt32(c.MemorySize)), "--memory-size", ""},
			{"Timeout (seconds)", fmt.Sprint(aws.ToInt32(c.Timeout)), "--timeout", ""},
			{"Handler", aws.ToString(c.Handler), "--handler", ""},
			{"Runtime", string(c.Runtime), "--runtime", ""},
			{"Description", aws.ToString(c.Description), "--description", ""},
			{"Execution role", aws.ToString(c.Role), "--role", ""},
			{"Temp disk /tmp (MB)", fmt.Sprint(disk), "--ephemeral-storage", "Size="},
		} {
			change := func(m *model) tea.Cmd {
				return m.ask(s.name, s.value, func(m *model, v string) tea.Cmd {
					if v == s.value {
						return nil
					}
					return m.change(r, cli("Set "+s.name, "lambda", "update-function-configuration", "--function-name", "$ID", s.flag, s.prefix+"$INPUT"), v)
				})
			}
			t.rows = append(t.rows, row{id: s.name, cells: []string{s.name, s.value}, open: change, edit: change})
		}
		return t, nil
	}, nil)
}

// setEnv replaces the function's environment, showing what differs.
func setEnv(fn, revision, what string, vars map[string]string) action {
	return action{
		name:    "Change environment",
		preview: func(_, _ string) (string, error) { return what, nil },
		sdk: func(ctx context.Context, cfg aws.Config, _, _ string) (string, error) {
			_, err := lambda.NewFromConfig(cfg).UpdateFunctionConfiguration(ctx, &lambda.UpdateFunctionConfigurationInput{
				FunctionName: &fn, RevisionId: &revision, Environment: &lambdatypes.Environment{Variables: vars},
			})
			if err != nil {
				return "", err
			}
			return "Environment updated.", nil
		},
	}
}

func (m *model) envPanel(r row) tea.Cmd {
	vars, revision := map[string]string{}, ""
	set := func(m *model, name, value, what string) tea.Cmd {
		next := maps.Clone(vars)
		next[name] = value
		return m.change(r, setEnv(r.id, revision, what, next), "")
	}
	load := func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Variable", "Value (hidden; enter to see and change)"}}
		c, err := functionConfig(ctx, cfg, r.id)
		if err != nil {
			return t, err
		}
		vars, revision = map[string]string{}, aws.ToString(c.RevisionId)
		if c.Environment != nil {
			if c.Environment.Error != nil {
				return t, errors.New("cannot read the variables: " + aws.ToString(c.Environment.Error.Message))
			}
			maps.Copy(vars, c.Environment.Variables)
		}
		for _, name := range slices.Sorted(maps.Keys(vars)) {
			change := func(m *model) tea.Cmd {
				return m.ask(name, vars[name], func(m *model, v string) tea.Cmd {
					if v == vars[name] {
						return nil
					}
					return set(m, name, v, "Change "+name+" to:\n"+v)
				})
			}
			t.rows = append(t.rows, row{id: name, cells: []string{name, "••••••••"}, open: change, edit: change,
				remove: func(m *model) tea.Cmd {
					next := maps.Clone(vars)
					delete(next, name)
					return m.change(r, setEnv(r.id, revision, "Remove "+name, next), "")
				}})
		}
		return t, nil
	}
	return m.panel("Environment "+r.id, r, load, func(m *model) tea.Cmd {
		return m.ask("New variable as NAME=value", "", func(m *model, v string) tea.Cmd {
			name, value, ok := strings.Cut(v, "=")
			if name = strings.TrimSpace(name); !ok || name == "" || revision == "" {
				m.status = "could not add: type it as NAME=value"
				return nil
			}
			return set(m, name, value, "Set "+name+" to:\n"+value)
		})
	})
}

// ---- EC2 ----

func ssmRun(instance string) action {
	return action{
		name:    "Run command",
		preview: func(_, input string) (string, error) { return "Script:\n" + input, nil },
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			var id string
			params := toJSON(map[string][]string{"commands": strings.Split(input, "\n")})
			err := awsJSON(ctx, cfg, &id, "ssm", "send-command", "--instance-ids", instance, "--document-name", "AWS-RunShellScript", "--parameters", params, "--query", "Command.CommandId")
			if err != nil {
				return "", err
			}
			for {
				select {
				case <-ctx.Done():
					return "Still running. Command ID " + id, nil
				case <-time.After(2 * time.Second):
				}
				var out struct{ Status, StandardOutputContent, StandardErrorContent string }
				err := awsJSON(ctx, cfg, &out, "ssm", "get-command-invocation", "--command-id", id, "--instance-id", instance)
				switch {
				case err != nil && strings.Contains(err.Error(), "InvocationDoesNotExist"):
				case err != nil:
					return "", err
				case out.Status != "Pending" && out.Status != "InProgress" && out.Status != "Delayed":
					text := out.Status + "\n\n── Output ──\n" + out.StandardOutputContent
					if out.StandardErrorContent != "" {
						text += "\n── Errors ──\n" + out.StandardErrorContent
					}
					return text, nil
				}
			}
		},
	}
}

func (m *model) tagPanel(r row) tea.Cmd {
	set := func(m *model, k, v string) tea.Cmd {
		return m.change(r, cli("Set tag", "ec2", "create-tags", "--resources", "$ID", "--tags", "$INPUT"), toJSON([]map[string]string{{"Key": k, "Value": v}}))
	}
	return m.panel("Tags "+r.id, r, func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Key", "Value"}}
		var tags []struct{ Key, Value string }
		if err := awsJSON(ctx, cfg, &tags, "ec2", "describe-tags", "--filters", "Name=resource-id,Values="+r.id, "--query", "Tags"); err != nil {
			return t, err
		}
		for _, tag := range tags {
			change := func(m *model) tea.Cmd {
				return m.ask(tag.Key, tag.Value, func(m *model, v string) tea.Cmd { return set(m, tag.Key, v) })
			}
			t.rows = append(t.rows, row{id: tag.Key, cells: []string{tag.Key, tag.Value}, open: change, edit: change,
				remove: func(m *model) tea.Cmd {
					return m.change(r, cli("Delete tag", "ec2", "delete-tags", "--resources", "$ID", "--tags", "$INPUT"), toJSON([]map[string]string{{"Key": tag.Key}}))
				}})
		}
		return t, nil
	}, func(m *model) tea.Cmd {
		return m.ask("New tag as Key=value", "", func(m *model, v string) tea.Cmd {
			k, value, ok := strings.Cut(v, "=")
			if !ok || k == "" {
				m.status = "could not add: type it as Key=value"
				return nil
			}
			return set(m, k, value)
		})
	})
}

// ---- SQS ----

func (m *model) queuePanel(r row) tea.Cmd {
	return m.panel("Messages "+r.id, r, func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Body", "Message ID"}}
		var out struct {
			Messages []struct{ MessageId, ReceiptHandle, Body string }
		}
		if err := awsJSON(ctx, cfg, &out, "sqs", "receive-message", "--queue-url", r.id, "--max-number-of-messages", "10", "--visibility-timeout", "0"); err != nil {
			return t, err
		}
		for _, msg := range out.Messages {
			body := msg.Body
			var indented bytes.Buffer
			if json.Indent(&indented, []byte(body), "", "  ") == nil {
				body = indented.String()
			}
			t.rows = append(t.rows, row{id: msg.MessageId, cells: []string{oneLine(msg.Body), msg.MessageId},
				open: func(m *model) tea.Cmd { return m.showText("Message "+msg.MessageId, body) },
				remove: func(m *model) tea.Cmd {
					return m.change(r, cli("Delete message", "sqs", "delete-message", "--queue-url", "$ID", "--receipt-handle", "$INPUT"), msg.ReceiptHandle)
				}})
		}
		return t, nil
	}, nil)
}

// ---- DynamoDB ----

// attr is a DynamoDB value such as {"S": "x"} as plain text.
func attr(v any) string {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return oneLine(toJSON(v))
	}
	for k, x := range m {
		switch k {
		case "S", "N":
			return fmt.Sprint(x)
		case "BOOL":
			return fmt.Sprint(x)
		case "NULL":
			return "null"
		}
	}
	return toJSON(v)
}

// itemsPanel scans the table, or queries one partition key when key is set.
func (m *model) itemsPanel(r row, key string) tea.Cmd {
	var keys []string // partition key first
	types := map[string]string{}
	put := func(m *model, text string) tea.Cmd {
		return m.editText(text, func(m *model, out string) tea.Cmd {
			if out == "" || out == strings.TrimSpace(text) {
				m.status = "nothing changed"
				return nil
			}
			return m.change(r, action{name: "Put item", args: []string{"dynamodb", "put-item", "--table-name", "$ID", "--item", "$INPUT"}, input: text}, out)
		})
	}
	load := func(ctx context.Context, cfg aws.Config) (table, error) {
		var desc struct {
			KeySchema            []struct{ AttributeName, KeyType string }
			AttributeDefinitions []struct{ AttributeName, AttributeType string }
		}
		if err := awsJSON(ctx, cfg, &desc, "dynamodb", "describe-table", "--table-name", r.id, "--query", "Table"); err != nil {
			return table{}, err
		}
		slices.SortFunc(desc.KeySchema, func(a, b struct{ AttributeName, KeyType string }) int { return cmp.Compare(a.KeyType, b.KeyType) })
		keys = nil
		for _, k := range desc.KeySchema {
			keys = append(keys, k.AttributeName)
		}
		for _, a := range desc.AttributeDefinitions {
			types[a.AttributeName] = a.AttributeType
		}
		if len(keys) == 0 {
			return table{}, errors.New("the table has no key schema")
		}
		args := []string{"dynamodb", "scan", "--table-name", r.id, "--max-items", "100"}
		if key != "" {
			args = []string{"dynamodb", "query", "--table-name", r.id, "--max-items", "100",
				"--key-condition-expression", "#k = :v",
				"--expression-attribute-names", toJSON(map[string]string{"#k": keys[0]}),
				"--expression-attribute-values", toJSON(map[string]any{":v": map[string]string{types[keys[0]]: key}})}
		}
		t := table{cols: append(slices.Clone(keys), "Other attributes")}
		var out struct{ Items []map[string]any }
		if err := awsJSON(ctx, cfg, &out, args...); err != nil {
			return t, err
		}
		for i, item := range out.Items {
			var cells, rest []string
			id := map[string]any{}
			for _, k := range keys {
				cells, id[k] = append(cells, attr(item[k])), item[k]
			}
			for _, k := range slices.Sorted(maps.Keys(item)) {
				if !slices.Contains(keys, k) {
					rest = append(rest, k+"="+attr(item[k]))
				}
			}
			text, _ := pretty(item)
			t.rows = append(t.rows, row{id: fmt.Sprint(i), cells: append(cells, strings.Join(rest, "  ")),
				open: func(m *model) tea.Cmd { return m.showText("Item "+cells[0], text) },
				edit: func(m *model) tea.Cmd { return put(m, text) },
				remove: func(m *model) tea.Cmd {
					return m.change(r, cli("Delete item", "dynamodb", "delete-item", "--table-name", "$ID", "--key", "$INPUT").bad(), toJSON(id))
				}})
		}
		return t, nil
	}
	title := "Items " + r.id
	if key != "" {
		title += " = " + key
	}
	return m.panel(title, r, load, func(m *model) tea.Cmd {
		if len(keys) == 0 {
			return nil
		}
		blank := map[string]any{}
		for _, k := range keys {
			blank[k] = map[string]string{types[k]: ""}
		}
		text, _ := pretty(blank)
		return put(m, text)
	})
}

// ---- values and files you can edit in place ----

// valueAction edits a secret or parameter starting from its current value.
func valueAction(typ, id string) (action, bool) {
	var get, put []string
	switch typ {
	case "AWS::SecretsManager::Secret":
		get = []string{"secretsmanager", "get-secret-value", "--secret-id", id, "--query", "SecretString"}
		put = []string{"secretsmanager", "put-secret-value", "--secret-id", id, "--secret-string"}
	case "AWS::SSM::Parameter":
		get = []string{"ssm", "get-parameter", "--name", id, "--with-decryption", "--query", "Parameter.Value"}
		put = []string{"ssm", "put-parameter", "--name", id, "--overwrite", "--value"}
	default:
		return action{}, false
	}
	return action{
		name: "Edit value",
		template: func(ctx context.Context, cfg aws.Config) (string, error) {
			var v *string
			if err := awsJSON(ctx, cfg, &v, get...); err != nil {
				return "", err
			}
			if v == nil {
				return "", errors.New("this value is binary; it cannot be edited as text")
			}
			return *v, nil
		},
		preview: lineDiff,
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			var out any
			if err := awsJSON(ctx, cfg, &out, append(slices.Clone(put), input)...); err != nil {
				return "", err
			}
			return "Value updated.", nil
		},
	}, true
}

// editObject edits a text file in S3.
func editObject(bucket, key string) action {
	url := "s3://" + bucket + "/" + key
	return action{
		name: "Edit file",
		template: func(ctx context.Context, cfg aws.Config) (string, error) {
			var head struct{ ContentLength float64 }
			if err := awsJSON(ctx, cfg, &head, "s3api", "head-object", "--bucket", bucket, "--key", key); err != nil {
				return "", err
			}
			if head.ContentLength > 1<<20 {
				return "", errors.New("over 1 MB; download it instead")
			}
			dir, err := os.MkdirTemp("", "atui-")
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(dir)
			file := filepath.Join(dir, "object")
			var out any
			if err := awsJSON(ctx, cfg, &out, "s3api", "get-object", "--bucket", bucket, "--key", key, file); err != nil {
				return "", err
			}
			b, err := os.ReadFile(file)
			if err == nil && !utf8.Valid(b) {
				err = errors.New("not a text file")
			}
			return string(b), err
		},
		preview: func(original, input string) (string, error) {
			d, err := lineDiff(original, input)
			return "Overwrite " + url + " (custom metadata and tags are not kept)\n\n" + d, err
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			dir, err := os.MkdirTemp("", "atui-")
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(dir)
			// Keep the extension so the content type is guessed the same way.
			file := filepath.Join(dir, "object"+path.Ext(key))
			if err := os.WriteFile(file, []byte(input+"\n"), 0o600); err != nil {
				return "", err
			}
			profile, _ := ctx.Value(profileKey{}).(string)
			return runAWS(ctx, profile, cfg.Region, "s3", "cp", file, url)
		},
	}
}

// uploadFile asks for a local file and copies it into the folder on screen.
func (m *model) uploadFile(folder string) tea.Cmd {
	return m.ask("Local file to upload", "", func(m *model, file string) tea.Cmd {
		file = strings.TrimSpace(file)
		if rest, ok := strings.CutPrefix(file, "~/"); ok {
			home, _ := os.UserHomeDir()
			file = filepath.Join(home, rest)
		}
		if st, err := os.Stat(file); err != nil || st.IsDir() {
			m.status = "could not upload: no such file " + file
			return nil
		}
		bucket, prefix, _ := strings.Cut(folder, "/")
		url := "s3://" + bucket + "/" + prefix + filepath.Base(file)
		return m.change(row{id: url, typ: "S3 object"}, cli("Upload", "s3", "cp", "$INPUT", url), file)
	})
}
