package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func press(m *model, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "shift+tab":
			msg = tea.KeyMsg{Type: tea.KeyShiftTab}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		}
		_, cmd = m.Update(msg)
	}
	return cmd
}

func TestBrowsePinAndRemember(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	set, err := loadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	old := builtins
	defer func() { builtins = old }()
	builtins = []service{{"fake", "Fake things", func(context.Context, aws.Config) (table, error) {
		return table{cols: []string{"Name"}, rows: []row{
			{id: "a", cells: []string{"alpha"}},
			{id: "b", cells: []string{"beta\x1b[31m"}, logs: "g"},
		}}, nil
	}}}
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, nil }

	cmd := press(m, "*", "enter") // favorite the service, then open it
	m.Update(cmd())
	press(m, "j", "f") // pin beta
	if got := m.visible(); got[0].id != "b" {
		t.Fatalf("pinned row not first: %+v", got)
	}
	if view := m.View(); strings.Contains(view, "\x1b[31m") || !strings.Contains(view, "★ beta") {
		t.Fatalf("bad view:\n%q", view)
	}
	press(m, "/", "q", "u") // q types into the filter rather than quitting
	if len(m.visible()) != 0 || m.top().filter != "qu" {
		t.Fatalf("filter %q", m.top().filter)
	}
	press(m, "esc", "esc")
	if m.top().kind != "home" {
		t.Fatal("esc did not go back")
	}

	got, err := loadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Recent, []string{"fake"}) || !slices.Equal(got.Favorites, []string{"fake"}) || !slices.Equal(got.Pinned, []string{"fake|b"}) {
		t.Fatalf("not remembered: %+v", got)
	}
}

func TestSwitchProfileReopensService(t *testing.T) {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.openService(builtins[0])
	stale := loadedMsg{s: m.top(), seq: m.top().seq}
	m.openPicker("profiles")
	m.switchTo("prod", "")
	if set.Profile != "prod" || len(m.stack) != 2 || m.top().service != builtins[0].id || !m.top().loading {
		t.Fatalf("profile=%q stack=%d", set.Profile, len(m.stack))
	}
	m.Update(stale) // the old profile's result must not land on the new screen
	if !m.top().loading {
		t.Fatal("stale result applied")
	}
}

func TestCorruptSettingsAreKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	os.WriteFile(path, []byte("{nope"), 0o600)
	if _, err := loadSettings(path); err == nil {
		t.Fatal("expected an error")
	}
}

func TestListProfiles(t *testing.T) {
	dir := t.TempDir()
	cfg, cred := filepath.Join(dir, "config"), filepath.Join(dir, "credentials")
	os.WriteFile(cfg, []byte("[default]\n[profile dev] # x\n[sso-session corp]\n[services s]\n"), 0o600)
	os.WriteFile(cred, []byte("[default]\n[ci]\n"), 0o600)
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", cred)
	if got := listProfiles(); !slices.Equal(got, []string{"ci", "default", "dev"}) {
		t.Fatal(got)
	}
}

func TestSignIn(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte("[profile sso]\nsso_session = c\n[profile role]\nrole_arn = x\nsource_profile = sso\n[profile keys]\nregion = a\n[profile proc]\ncredential_process = p\n"), 0o600)
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", cfg+".none")
	for profile, want := range map[string]string{"sso": "sso login --profile sso", "role": "sso login --profile sso", "keys": "configure --profile keys", "proc": ""} {
		if args, _ := signIn(profile); strings.Join(args, " ") != want {
			t.Errorf("%s: %v", profile, args)
		}
	}
}

func TestTypingOnHomeAndSaving(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	set, _ := loadSettings(path)
	set.Pinned = []string{"ec2|i-123"}
	set.Sort = map[string]int{"ec2": 99}
	m := newModel(set)
	for typed, want := range map[string]string{
		"ec2": "ec2", "lambda": "lambda", "s3": "AWS::S3::Bucket", "sqs": "AWS::SQS::Queue", "quit": "cmd:quit",
		"region": "cmd:region", "invoke": "lambda", "i-123": "pin:ec2|i-123",
	} {
		for _, c := range typed {
			press(m, string(c))
		}
		if got := m.visible(); len(got) == 0 || got[0].id != want {
			t.Errorf("typing %q found %v", typed, got)
		}
		press(m, "esc")
	}
	for _, c := range "lambda" {
		press(m, string(c))
	}
	press(m, "enter")
	if m.top().service != "lambda" || m.stack[0].filter != "" {
		t.Fatal("enter did not open lambda")
	}
	m.Update(loadedMsg{s: m.top(), seq: m.top().seq}) // start again: home, not the last service
	press(m, "esc")
	if newModel(set).top().kind != "home" || newModel(set).Init() == nil || len(newModel(set).stack) != 1 {
		t.Fatal("did not start on home")
	}

	// A pin opens its service with that resource selected, despite the bogus saved sort.
	m.openHome(row{id: "pin:ec2|i-123"})
	m.Update(loadedMsg{s: m.top(), seq: m.top().seq, result: result{table: table{cols: []string{"Name"}, rows: []row{
		{id: "i-000", cells: []string{"a"}}, {id: "i-123", cells: []string{"b"}},
	}}}})
	if r, _ := m.selected(); r.id != "i-123" {
		t.Fatal("pin not selected:", r.id)
	}

	for _, id := range []string{"child:s3:b/dir/", "child:ecs:c", "child:Images:repo"} {
		if _, ok := serviceByID(id); !ok {
			t.Error("pins here cannot be reopened:", id)
		}
	}

	m.addHistory("s3 ls")
	m.addHistory("ssm put-parameter --value hunter2")
	m.setWindow(3)
	m.pickRegion("eu-west-1")
	got, _ := loadSettings(path)
	if !slices.Equal(got.History, []string{"s3 ls"}) || got.Range != short(windows[3]) || got.Regions[""] != "eu-west-1" {
		t.Fatalf("not saved: %+v", got)
	}

	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	file, err := export("Logs /aws/x", "txt", "a\x1b[31mb\n")
	if b, _ := os.ReadFile(file); err != nil || string(b) != "ab\n" {
		t.Fatalf("export %q %v", b, err)
	}
}

func TestChartsAndHelpers(t *testing.T) {
	got := bars([]float64{0, math.NaN(), 10, 5}, 4, 2)
	if got[0] != "  █ " || got[1] != "▁ ██" {
		t.Fatalf("%q", got)
	}
	// Downsampling keeps the spike.
	if got := bars([]float64{0, 0, 9, 0}, 2, 1); got[0] != "▁█" {
		t.Fatalf("%q", got)
	}
	if short(168*time.Hour) != "7d" || short(3*time.Hour) != "3h" || short(15*time.Minute) != "15m" {
		t.Fatal("short")
	}
	if got := summary(`{"b":1,"a":"x","c":{}}`); got != "a=x  b=1" {
		t.Fatal(got)
	}
}

func TestPatch(t *testing.T) {
	got, err := patch(`{"A":1,"B":"x","C/d":true,"Big":9007199254740993}`, `{"A":2,"B":"x","E":[],"Big":9007199254740993}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"op":"remove","path":"/C~1d"},{"op":"add","path":"/A","value":2},{"op":"add","path":"/E","value":[]}]`
	var b bytes.Buffer
	json.Compact(&b, []byte(got))
	if b.String() != want {
		t.Fatal(b.String())
	}
	for _, bad := range []string{`{}x{`, `[1]`, `null`, `{`, `{"A":1}{}`} {
		if _, err := patch(`{"A":1}`, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestCommandsUseChosenProfileAndKeepNamesInert(t *testing.T) {
	env := cliEnv([]string{"AWS_ACCESS_KEY_ID=k", "AWS_PROFILE=other", "PATH=/bin"}, "prod", "eu-west-1", "x")
	if slices.Contains(env, "AWS_ACCESS_KEY_ID=k") || slices.Contains(env, "AWS_PROFILE=other") || !slices.Contains(env, "AWS_PROFILE=prod") {
		t.Fatal(env)
	}
	evil := "a'; rm -rf / #$(x)"
	out, err := exec.Command("sh", "-c", "printf %s "+quote(evil)).Output()
	if err != nil || string(out) != evil {
		t.Fatalf("%q %v", out, err)
	}
	if got := expand([]string{"s3://$ID/", "$INPUT"}, evil, "$ID"); got[0] != "s3://"+evil+"/" || got[1] != "$ID" {
		t.Fatal(got)
	}
}

func TestDestructiveActionNeedsTypedWord(t *testing.T) {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, nil }
	ran := 0
	del := action{name: "Delete", danger: true, sdk: func(context.Context, aws.Config, string, string) (string, error) {
		ran++
		return "gone", nil
	}}
	m.stack = append(m.stack, &screen{kind: "list"})
	list := m.top()
	m.start(del, row{id: "thing"})
	if press(m, "y", "enter") != nil || press(m, "enter") != nil || m.top().kind != "confirm" {
		t.Fatal("ran without the word")
	}
	cmd := press(m, "d", "e", "l", "e", "t", "e", "enter")
	m.Update(cmd())
	if ran != 1 || m.top().text != "gone" {
		t.Fatal(ran, m.top().text)
	}
	if press(m, "r") != nil {
		t.Fatal("refresh would repeat the action")
	}
	list.load = func(context.Context, aws.Config, time.Duration) (result, error) { return result{}, nil }
	if press(m, "esc") == nil {
		t.Fatal("list not reloaded after a change")
	}
}

func TestEveryScreenFitsTheTerminal(t *testing.T) {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	set.Favorites = []string{"lambda"}
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{}, nil }
	del := deleteAction("AWS::X::Y", "i")
	screens := []*screen{
		{kind: "list", service: "ec2", title: "EC2", table: table{cols: []string{"Name", "State"}, rows: []row{{id: "a", cells: []string{strings.Repeat("x", 300), "running"}}}}},
		{kind: "text", title: "t", text: strings.Repeat(`{"k": "v"} `, 200)},
		{kind: "text", title: "m", charts: []chart{{"Errors", "Sum", []float64{1, 2}}, {"B", "Sum", nil}, {"C", "Sum", []float64{math.NaN()}}}},
		{kind: "list", title: "e", err: context.DeadlineExceeded},
		{kind: "actions", title: "a", acts: []action{del}, table: table{rows: []row{{id: "Delete", cells: []string{"Delete"}}}}},
		{kind: "confirm", title: "c", text: "Action: x\nTarget: y", pending: &pending{a: del}},
		{kind: "help", title: "help"},
	}
	home := m.stack[0]
	for _, size := range [][2]int{{200, 60}, {100, 30}, {80, 24}, {50, 12}, {24, 8}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, s := range append(screens, home) {
			m.stack = []*screen{home, s}
			lines := strings.Split(m.View(), "\n")
			if len(lines) > size[1] {
				t.Errorf("%s at %v: %d lines", s.kind, size, len(lines))
			}
			for _, l := range lines {
				if ansi.StringWidth(l) > size[0] {
					t.Errorf("%s at %v: line too wide: %q", s.kind, size, l)
					break
				}
			}
		}
	}
}

func TestHomeMovesDownOneAtATime(t *testing.T) {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	for i := 1; i < len(m.visible()); i++ {
		press(m, "down")
		if m.top().cursor != i {
			t.Fatal("skipped at", i)
		}
		if !strings.Contains(m.View(), "▶ "+m.visible()[i].cells[0]) {
			t.Fatal("selection off screen:", m.visible()[i].cells[0])
		}
	}
	if natural("9", "128") >= 0 || natural("b", "A") <= 0 {
		t.Fatal("natural order")
	}
}
