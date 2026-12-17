package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func allViews() []view {
	var out []view
	for _, v := range append(slices.Collect(maps.Values(views)), allRelated()...) {
		out = append(out, v)
		if v.drill != nil {
			out = append(out, *v.drill)
		}
	}
	return out
}

type shape struct {
	Type    string
	Member  struct{ Shape string }
	Members map[string]struct{ Shape string }
}

type apiModel struct {
	Operations map[string]struct {
		Input, Output struct{ Shape string }
	}
	Shapes map[string]shape
}

func squash(s string) string { return strings.ToLower(strings.ReplaceAll(s, "-", "")) }

// lookup follows a simple JMESPath through the output shape.
func (m apiModel) lookup(at, path string) (string, bool) {
	if inner, ok := strings.CutPrefix(path, "length("); ok {
		path = strings.TrimSuffix(inner, ")")
	}
	if i := strings.Index(path, "[?"); i >= 0 { // Tags[?Key=='Name']|[0].Value
		path = path[:i] + "[0]" + path[strings.LastIndex(path, "]")+1:]
	}
	if path == "@" {
		return at, true
	}
	for _, part := range strings.Split(path, ".") {
		name, index, indexed := strings.Cut(part, "[")
		next, ok := m.Shapes[at].Members[name]
		if !ok {
			return "", false
		}
		at = next.Shape
		if indexed && index != "" {
			at = m.Shapes[at].Member.Shape
		}
	}
	return at, true
}

// Every command, flag and field name must exist in the installed CLI's API
// definitions. Offline: AWSCLI_CHECK=1 go test -run Columns
func TestColumnsMatchCLIOutput(t *testing.T) {
	if os.Getenv("AWSCLI_CHECK") == "" {
		t.Skip("set AWSCLI_CHECK=1 to run")
	}
	bin, err := exec.LookPath("aws")
	if err != nil {
		t.Skip("no aws CLI")
	}
	bin, _ = filepath.EvalSymlinks(bin)
	data := filepath.Join(filepath.Dir(bin), "awscli", "botocore", "data")
	for _, v := range allViews() {
		words := strings.Fields(v.cmd)
		service := words[0]
		if service == "deploy" {
			service = "codedeploy"
		}
		if service == "s3api" {
			service = "s3"
		}
		files, _ := filepath.Glob(filepath.Join(data, service, "*", "service-2.json"))
		if len(files) == 0 {
			t.Errorf("%s: no API definition under %s", v.cmd, data)
			continue
		}
		b, err := os.ReadFile(files[len(files)-1])
		var m apiModel
		if err != nil || json.Unmarshal(b, &m) != nil {
			t.Fatal(files[0], err)
		}
		input, output := "", ""
		for name, op := range m.Operations {
			if strings.ToLower(name) == squash(words[1]) {
				input, output = op.Input.Shape, op.Output.Shape
			}
		}
		if output == "" {
			t.Errorf("%s: no such command", v.cmd)
			continue
		}
		for _, w := range words[2:] {
			flag, isFlag := strings.CutPrefix(w, "--")
			known := flag == "max-items"
			for member := range m.Shapes[input].Members {
				known = known || strings.ToLower(member) == squash(flag)
			}
			if isFlag && !known {
				t.Errorf("%s: no flag %s", v.cmd, w)
			}
		}
		// "a[].b[]" flattens nested lists; the checker reads it as a[0].b.
		list, ok := m.lookup(output, strings.ReplaceAll(strings.TrimSuffix(v.path, "[]"), "[].", "[0]."))
		if !ok || m.Shapes[list].Type != "list" {
			t.Errorf("%s: %q is not a list in the output", v.cmd, v.path)
			continue
		}
		item := m.Shapes[list].Member.Shape
		for _, c := range append([]string{"id=" + v.id}, v.cols...) {
			_, expr, _ := strings.Cut(c, "=")
			if _, ok := m.lookup(item, expr); !ok {
				t.Errorf("%s: no field %q", v.cmd, expr)
			}
		}
	}
}

func TestViewRowsAndDrill(t *testing.T) {
	v := views["AWS::Route53::HostedZone"]
	got := v.rows([][]any{{"/hostedzone/Z1", "a.com.", 3.0, false, map[string]any{"Id": "/hostedzone/Z1"}}, {"short"}})
	if len(got.rows) != 1 || got.rows[0].id != "Z1" || !slices.Equal(got.rows[0].cells, []string{"a.com.", "3", "false"}) {
		t.Fatalf("%+v", got.rows)
	}
	if c := got.rows[0].child; c == nil || c.name != "Records · a.com." {
		t.Fatal("no drill-down")
	}
	text, _ := got.rows[0].detail(context.Background(), aws.Config{})
	if !strings.Contains(text, `"Id"`) {
		t.Fatal(text)
	}
	if size(1536) != "1.5 KB" || size(5) != "5 B" || natural("900 KB", "1 MB") >= 0 {
		t.Fatal("sizes")
	}
}

func allRelated() (out []view) {
	out = append(out, historyView)
	for _, vs := range relatedTabs {
		out = append(out, vs...)
	}
	return out
}

func TestEveryHomeEntryOpens(t *testing.T) {
	for _, c := range categories {
		for _, id := range c.ids {
			if _, ok := serviceByID(id); !ok && id != "types" {
				t.Error("unknown service on home:", id)
			}
		}
	}
	for id := range views {
		if !slices.ContainsFunc(categories, func(c category) bool { return slices.Contains(c.ids, id) }) {
			t.Error("not on home:", id)
		}
	}
}
