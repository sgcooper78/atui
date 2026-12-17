package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestConsoleURLAndCSV(t *testing.T) {
	for _, c := range []struct{ typ, id, want string }{
		{"AWS::Lambda::Function", "fn", "https://eu-west-1.console.aws.amazon.com/lambda/home?region=eu-west-1#/functions/fn"},
		{"AWS::Logs::LogGroup", "/aws/x", "https://eu-west-1.console.aws.amazon.com/cloudwatch/home?region=eu-west-1#logsV2:log-groups/log-group/$252Faws$252Fx"},
		{"AWS::SecretsManager::Secret", "arn:aws:secretsmanager:r:1:secret:db-pass-AbC123", "https://eu-west-1.console.aws.amazon.com/secretsmanager/secret?name=db-pass&region=eu-west-1"},
		{"", "x", "https://eu-west-1.console.aws.amazon.com/console/home?region=eu-west-1"},
	} {
		if got := consoleURL(c.typ, c.id, "eu-west-1"); got != c.want {
			t.Error(got)
		}
	}
	got := toCSV([]string{"Name", "IP"}, []row{{cells: []string{"=cmd()", "-"}}, {cells: []string{"a,b", "1"}}})
	if got != "Name,IP\n'=cmd(),-\n\"a,b\",1\n" {
		t.Errorf("%q", got)
	}
}

func TestCopyHistoryAndAllRegions(t *testing.T) {
	bin := t.TempDir()
	clip := filepath.Join(bin, "clip")
	os.WriteFile(filepath.Join(bin, "pbcopy"), []byte("#!/bin/sh\ncat > "+clip+"\n"), 0o700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	m := testModel(t)

	m.openResource(row{id: "i-1", typ: "AWS::EC2::Instance", cells: []string{"web"}})
	press(m, "y")
	if b, _ := os.ReadFile(clip); string(b) != "i-1" {
		t.Fatalf("copied %q", b)
	}
	if m.tabNamed("History") < 0 {
		t.Fatal("no history tab")
	}
	if _, ok := serviceByID(relatedService("AWS::EC2::Instance", historyView, "i-1").id); !ok {
		t.Fatal("a pin in History cannot be reopened")
	}

	old := builtins
	defer func() { builtins = old }()
	builtins = []service{{"ec2", "EC2", func(_ context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Name"}}
		if cfg.Region == "eu-west-1" {
			t.rows = []row{{id: "i-9", cells: []string{"far"}}}
		}
		return t, nil
	}}}
	m.stack = m.stack[:1]
	m.push(&screen{kind: "list", service: "ec2", table: table{cols: []string{"Name"}}})
	m.Update(m.allRegions()())
	rows := m.visible()
	if len(rows) != 1 || strings.Join(rows[0].cells, " ") != "eu-west-1 far" {
		t.Fatalf("%+v", rows)
	}
	press(m, "enter")
	if m.set.Region != "eu-west-1" || m.top().service != "ec2" || m.top().want != "i-9" {
		t.Fatal("did not switch to the row's region:", m.set.Region, m.top().want)
	}
}
