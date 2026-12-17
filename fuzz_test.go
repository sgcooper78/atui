package main

import (
	"context"
	"errors"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Random keys on every screen with made-up data: nothing may panic or overflow
// the terminal. Commands are never run, so nothing leaves the machine.
func TestRandomKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "cred"))
	os.WriteFile(filepath.Join(dir, "config"), []byte("[default]\n[profile dev]\n"), 0o600)
	t.Chdir(dir)

	special := []tea.KeyType{tea.KeyEnter, tea.KeyEnter, tea.KeyEsc, tea.KeyUp, tea.KeyDown, tea.KeyDown, tea.KeyLeft, tea.KeyTab,
		tea.KeyBackspace, tea.KeySpace, tea.KeyPgUp, tea.KeyPgDown, tea.KeyHome, tea.KeyEnd, tea.KeyCtrlP, tea.KeyCtrlG, tea.KeyCtrlE, tea.KeyTab, tea.KeyShiftTab, tea.KeyRight}
	runes := []rune("abcdefghijklmnopqrstuvwxyz0123456789:/?*[] -.")
	types := slices.Sorted(maps.Keys(typeActions))

	for seed := range 60 {
		rng := rand.New(rand.NewSource(int64(seed)))
		set, _ := loadSettings(filepath.Join(dir, "s.json"))
		m := newModel(set)
		m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{Region: "us-east-1"}, nil }
		var trail []string
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("seed %d: panic %v after %s\n%s", seed, p, strings.Join(trail[max(0, len(trail)-25):], " "), debug.Stack())
				}
			}()
			width, height := 120, 40
			for step := range 1500 {
				if step%97 == 0 {
					width, height = 20+rng.Intn(200), 6+rng.Intn(60)
					m.Update(tea.WindowSizeMsg{Width: width, Height: height})
				}
				if s := m.top(); s.loading && rng.Intn(4) > 0 {
					msg := loadedMsg{s: s, seq: s.seq}
					switch rng.Intn(6) {
					case 0:
						msg.err = errors.New(strings.Repeat("boom \x1b[31m", rng.Intn(40)))
					case 1:
						msg.table = table{cols: []string{"Name"}}
					default:
						msg.table = table{cols: []string{"Name", "State", "N"}}
						for i := range rng.Intn(80) {
							r := row{id: string(runes[rng.Intn(26)]), typ: types[rng.Intn(len(types))], cells: []string{strings.Repeat("é界", rng.Intn(30)), "running", "9"}}
							if i%3 == 0 {
								r.logs, r.metrics = "g", metricsOf("n", "d", "v", "A")
								r.detail = static(map[string]any{"a": 1})
							}
							if i%5 == 0 {
								r.typ, r.child = "", &service{id: "child:x", name: "child", list: listLogGroups}
							}
							msg.table.rows = append(msg.table.rows, r)
						}
						if s.kind == "text" {
							msg.table, msg.text = table{}, strings.Repeat("01-02 03:04:05  ERROR {\"a\": 1}\n", rng.Intn(100))
						}
					}
					m.Update(msg)
				}
				key := tea.KeyMsg{Type: special[rng.Intn(len(special))]}
				if rng.Intn(2) == 0 {
					key = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{runes[rng.Intn(len(runes))]}}
				}
				trail = append(trail, key.String())
				m.Update(key)
				lines := strings.Split(m.View(), "\n")
				if len(lines) > max(height, 6) && height >= 8 {
					t.Fatalf("seed %d: %d lines in %dx%d on %s after %v", seed, len(lines), width, height, m.top().kind, trail[max(0, len(trail)-10):])
				}
				for _, l := range lines {
					if ansi.StringWidth(l) > width {
						t.Fatalf("seed %d: line wider than %d on %s", seed, width, m.top().kind)
					}
				}
			}
		}()
	}
}
