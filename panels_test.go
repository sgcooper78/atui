package main

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
)

func TestResourcePageAndSavedEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	set, _ := loadSettings(path)
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, nil }
	m.push(&screen{kind: "list", service: "lambda", table: table{cols: []string{"Name"}, rows: []row{
		{id: "fn", typ: "AWS::Lambda::Function", logs: "g", cells: []string{"fn"}, detail: static(map[string]any{"Runtime": "nodejs", "MemorySize": 128})},
	}}})

	cmd := press(m, "enter")
	if m.top().kind != "resource" {
		t.Fatal("enter did not open the resource page:", m.top().kind)
	}
	m.Update(cmd())
	view := m.View()
	menu := view + strings.Join(m.top().tabs.names, " ")
	for _, r := range m.top().table.rows {
		menu += r.id
	}
	for _, want := range []string{"MemorySize", "Test", "Code", "Environment", "Triggers", "Versions", "Logs", "Delete"} {
		if !strings.Contains(menu, want) {
			t.Error("resource page lacks", want)
		}
	}
	if strings.Contains(view, `"Runtime"`) {
		t.Error("resource page dumps JSON")
	}

	press(m, "2") // the Test tab
	if m.top().kind != "panel" {
		t.Fatal("no test panel:", m.top().kind)
	}
	// Name a new event; the editor itself is skipped by delivering its result.
	press(m, "n")
	for _, c := range "smoke" {
		press(m, string(c))
	}
	panel := m.stack[len(m.stack)-2]
	press(m, "enter")
	if m.top() != panel {
		t.Fatal("name box did not close")
	}
	m.saveInput("AWS::Lambda::Function|fn", "smoke", `{"a":1}`)
	m.rebuild()
	m.top().cursor = 0
	press(m, "enter") // run it
	if m.top().kind != "confirm" || !strings.Contains(m.top().text, `{"a":1}`) {
		t.Fatal("running a saved event should confirm with its payload:", m.top().kind)
	}
	press(m, "esc")
	reloaded, _ := loadSettings(path)
	if reloaded.Saved["AWS::Lambda::Function|fn"]["smoke"] != `{"a":1}` {
		t.Fatal("event not saved")
	}
	press(m, "x")
	if len(m.set.Saved["AWS::Lambda::Function|fn"]) != 0 || strings.Contains(m.View(), "▶ smoke") {
		t.Fatal("x did not remove the event")
	}

	// An invalid event cannot be run.
	m.change(row{id: "fn"}, invokeAction("fn"), "{nope")
	if m.top().pending.valid() || press(m, "y", "enter") != nil {
		t.Fatal("invalid JSON was runnable")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
}

func TestRewriteZip(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, n := range []string{"a.js", "b.js"} {
		f, _ := w.Create(n)
		f.Write([]byte(n))
	}
	w.Close()
	names := func(z []byte) (out []string) {
		r, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.File {
			out = append(out, f.Name)
		}
		return out
	}
	text := "new"
	added, err := rewriteZip(b.Bytes(), "c.js", &text, true)
	if got, _ := readEntry(added, "c.js"); err != nil || got != "new" || !slices.Equal(names(added), []string{"a.js", "b.js", "c.js"}) {
		t.Fatal("add", err, names(added))
	}
	removed, err := rewriteZip(b.Bytes(), "a.js", nil, true)
	if err != nil || !slices.Equal(names(removed), []string{"b.js"}) {
		t.Fatal("remove", err)
	}
	if _, err := rewriteZip(b.Bytes(), "zz", nil, true); err == nil {
		t.Fatal("deleting a missing file should fail")
	}
}

func TestReportsAndValues(t *testing.T) {
	got := invokeReport(200, "", []byte(`{"ok":true}`), "REPORT RequestId: x\tDuration: 12.3 ms\tBilled Duration: 13 ms\tMemory Size: 128 MB\tMax Memory Used: 60 MB\t\n", 0)
	for _, want := range []string{"SUCCEEDED", "duration 12.3 ms", "60 MB of 128 MB", `"ok": true`} {
		if !strings.Contains(got, want) {
			t.Error("report lacks", want, got)
		}
	}
	if attr(map[string]any{"S": "x"}) != "x" || attr(map[string]any{"N": "5"}) != "5" {
		t.Error("attr")
	}
	f := facts(`{"Name":"n","Environment":{"Variables":{"SECRET":"x"}},"State":{"Name":"running"}}`)
	if len(f) != 2 || f[0] != [2]string{"Name", "n"} || f[1] != [2]string{"State.Name", "running"} {
		t.Error("facts", f)
	}
}

func TestItemsAndQueuePanelsWithFakeCLI(t *testing.T) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "aws"), []byte(`#!/bin/sh
case "$2" in
describe-table) echo '{"KeySchema":[{"AttributeName":"sk","KeyType":"RANGE"},{"AttributeName":"pk","KeyType":"HASH"}],"AttributeDefinitions":[{"AttributeName":"pk","AttributeType":"S"},{"AttributeName":"sk","AttributeType":"N"}]}' ;;
scan) echo '{"Items":[{"pk":{"S":"user1"},"sk":{"N":"7"},"name":{"S":"Ann"}}]}' ;;
receive-message) echo '{"Messages":[{"MessageId":"m1","ReceiptHandle":"rh","Body":"{\"a\":1}"}]}' ;;
esac
`), 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{Region: "us-east-1"}, nil }

	m.Update(m.itemsPanel(row{id: "tbl", typ: "AWS::DynamoDB::Table"}, "")())
	if got := m.visible(); m.top().err != nil || len(got) != 1 || !slices.Equal(got[0].cells, []string{"user1", "7", "name=Ann"}) {
		t.Fatal("items", m.top().err, got)
	}
	press(m, "x") // delete names exactly the key, and needs the typed words
	if p := m.top().pending; p == nil || !p.a.danger || p.input != `{"pk":{"S":"user1"},"sk":{"N":"7"}}` {
		t.Fatalf("delete: %+v", m.top().pending)
	}
	press(m, "esc")

	m.Update(m.queuePanel(row{id: "q", typ: "AWS::SQS::Queue"})())
	if got := m.visible(); m.top().err != nil || len(got) != 1 || got[0].cells[0] != `{"a":1}` {
		t.Fatal("queue", m.top().err, got)
	}
}

func TestTabsSwitchAndKeepState(t *testing.T) {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, nil }
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m.openResource(row{id: "i-1", typ: "AWS::EC2::Instance", metrics: metricsFor("AWS::EC2::Volume", "v", "")})
	tabs := m.top().tabs
	if want := []string{"Overview", "Run", "Tags", "Volumes", "Security groups", "Network", "History", "Metrics"}; !slices.Equal(tabs.names, want) {
		t.Fatal(tabs.names)
	}
	if !strings.Contains(m.View(), "4 Volumes") {
		t.Fatal("no tab bar")
	}
	depth := len(m.stack)
	press(m, "4")
	volumes := m.top()
	press(m, "tab", "shift+tab")
	if m.top() != volumes || len(m.stack) != depth || tabs.cur != 3 {
		t.Fatal("switching tabs should reuse the screen", len(m.stack), tabs.cur)
	}
	m.markStale()
	if !tabs.screens[0].stale {
		t.Fatal("other tabs not reloaded after a change")
	}
	press(m, "esc")
	if len(m.stack) != depth-1 {
		t.Fatal("esc should leave the resource, not step through tabs")
	}

	if s, ok := serviceByID(relatedService("AWS::EC2::Instance", relatedTabs["AWS::EC2::Instance"][0], "i-1").id); !ok || s.name != "Volumes · i-1" {
		t.Fatal("a pin in a related tab cannot be reopened", s.name)
	}
	if got := metricsFor("AWS::ElasticLoadBalancingV2::LoadBalancer", "arn:aws:elasticloadbalancing:r:1:loadbalancer/net/n/abc", ""); got.value != "net/n/abc" || got.namespace != "AWS/NetworkELB" {
		t.Fatal(got)
	}
	if got := metricsFor("AWS::S3::Bucket", "b", "b").names[1]; got.dim != "StorageType" || got.value != "AllStorageTypes" {
		t.Fatal(got)
	}
}
