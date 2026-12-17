package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCommandShortcuts(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte("[profile prod]\n"), 0o600)
	t.Setenv("AWS_CONFIG_FILE", cfg)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", cfg+".none")
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)

	m.runLine("profile prod")
	m.runLine("region eu-west-1")
	if set.Profile != "prod" || set.Region != "eu-west-1" {
		t.Fatal(set.Profile, set.Region)
	}
	m.runLine("profile nope")
	m.runLine("region moon")
	if set.Profile != "prod" || set.Region != "eu-west-1" {
		t.Fatal("bad value accepted", set.Profile, set.Region)
	}
	m.runLine("ec2")
	m.runLine("s3")
	if len(m.stack) != 2 || m.top().service != "AWS::S3::Bucket" {
		t.Fatal("jump", len(m.stack), m.top().service)
	}
	m.runLine("ec2 describe-instances")
	if m.top().title != "aws ec2 describe-instances" {
		t.Fatal("CLI command treated as a jump:", m.top().title)
	}
	m.runLine("home")
	if len(m.stack) != 1 {
		t.Fatal("home")
	}
	if got := completions("reg"); !slices.Equal(got, []string{"region"}) {
		t.Fatal(got)
	}
	if got := completions("profile p"); !slices.Equal(got, []string{"profile prod"}) {
		t.Fatal(got)
	}
	for alias, id := range aliases {
		if _, ok := serviceByID(id); !ok {
			t.Error("alias to nothing:", alias)
		}
	}
}
