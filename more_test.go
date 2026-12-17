package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func testModel(t *testing.T) *model {
	set, _ := loadSettings(filepath.Join(t.TempDir(), "s.json"))
	m := newModel(set)
	m.loadConfig = func(context.Context, string, string) (aws.Config, error) { return aws.Config{Region: "us-east-1"}, nil }
	return m
}

func TestReferences(t *testing.T) {
	doc := `{"Role":"arn:aws:iam::1:role/service-role/r","VpcId":"vpc-0123456789","SecurityGroupIds":["sg-0123456789"],
	"Source":"arn:aws:dynamodb:us-east-1:1:table/users/stream/x","Far":"arn:aws:sqs:eu-west-1:1:q","Q":"arn:aws:sqs:us-east-1:1:jobs",
	"LogGroup":"/aws/lambda/f","Self":"arn:aws:lambda:us-east-1:1:function:me","note":"not-a-ref i-zzz"}`
	got := references(doc, "us-east-1", "me")
	want := []ref{
		{"AWS::Logs::LogGroup", "/aws/lambda/f"},
		{"AWS::SQS::Queue", "https://sqs.us-east-1.amazonaws.com/1/jobs"},
		{"AWS::IAM::Role", "r"},
		{"AWS::EC2::SecurityGroup", "sg-0123456789"},
		{"AWS::DynamoDB::Table", "users"},
		{"AWS::EC2::VPC", "vpc-0123456789"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if r := linkRow("AWS::Lambda::Function", "f"); r.logs == "" || r.metrics == nil || r.detail == nil {
		t.Fatal("a linked function lacks its tabs")
	}
}

func TestOverviewLinksToRelated(t *testing.T) {
	m := testModel(t)
	cmd := m.openResource(row{id: "f", typ: "AWS::Lambda::Function", cells: []string{"f"},
		detail: static(map[string]any{"Role": "arn:aws:iam::1:role/runner"})})
	m.Update(cmd())
	i := slices.IndexFunc(m.visible(), func(r row) bool { return r.group == "Related" })
	if i < 0 {
		t.Fatal("no related entry")
	}
	m.top().cursor = i
	press(m, "enter")
	if m.top().kind != "resource" || m.top().item.id != "runner" || m.top().item.typ != "AWS::IAM::Role" {
		t.Fatal("did not open the role")
	}
}

func TestFormBuildsTheChange(t *testing.T) {
	fields, err := schemaFields(`{"properties":{"Name":{"type":"string"},"Size":{"type":"integer"},"Kind":{"type":"string","enum":["a","b"]},
		"On":{"type":"boolean"},"Arn":{"type":"string"},"Fixed":{"type":"string"},"Tags":{"type":"array"}},
		"required":["Name"],"readOnlyProperties":["/properties/Arn"],"createOnlyProperties":["/properties/Fixed"]}`, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fields {
		names = append(names, f.name)
	}
	if !slices.Equal(names, []string{"Name", "Kind", "On", "Size", "Tags"}) {
		t.Fatal(names)
	}
	if _, err := fields[3].parse("ten"); err == nil {
		t.Fatal("a word is not a number")
	}

	m := testModel(t)
	state := &formState{fields: fields, original: `{"Name":"x","Size":1,"Arn":"a"}`, values: map[string]any{"Name": "x", "Size": json.Number("1"), "Arn": "a"}}
	m.push(&screen{kind: "panel", keep: true, item: &row{id: "r", typ: "AWS::X::Y"}})
	m.top().table = state.table(nil, nil, "Save changes")
	// Type a new size into its box.
	m.top().cursor = slices.IndexFunc(m.visible(), func(r row) bool { return r.id == "Size" })
	press(m, "enter")
	if m.top().kind != "input" || m.top().text != "1" {
		t.Fatal("no box with the current value:", m.top().kind, m.top().text)
	}
	press(m, "2", "enter")
	// Pick from a list.
	m.top().cursor = slices.IndexFunc(m.visible(), func(r row) bool { return r.id == "Kind" })
	press(m, "enter")
	if m.top().kind != "choice" {
		t.Fatal("no choices:", m.top().kind)
	}
	press(m, "down", "enter")
	input, _ := pretty(state.values)
	got, err := patch(state.original, input)
	if err != nil || !strings.Contains(got, `"/Size"`) || !strings.Contains(got, "12") || !strings.Contains(got, `"b"`) || strings.Contains(got, "Arn") || strings.Contains(got, "/Name") {
		t.Fatal(got, err)
	}
	env := field{name: "Environment", kind: "object"}
	if got := env.hidden(map[string]any{"Variables": map[string]any{"KEY": "hunter2"}}); strings.Contains(got, "hunter2") {
		t.Fatal("secrets on screen")
	}
	// A form is never reloaded over what was typed.
	m.markStale()
	if m.top().stale {
		t.Fatal("form marked stale")
	}
}

func TestOneMissingValueGetsABox(t *testing.T) {
	m := testModel(t)
	a := cli("Change instance type", "ec2", "modify-instance-attribute", "--instance-id", "$ID", "--instance-type").finish()
	m.start(a, row{id: "i-1"})
	if m.top().kind != "input" || m.cmdline != nil {
		t.Fatal("expected a box")
	}
	for _, c := range "t3.micro" {
		press(m, string(c))
	}
	press(m, "enter")
	if m.top().kind != "confirm" || !strings.Contains(m.top().text, "--instance-type t3.micro") {
		t.Fatal(m.top().kind, m.top().text)
	}
	port := cli("Port forward", "ssm", "start-session", "--parameters", "localPortNumber=8080,portNumber=")
	if missingValue(port.args) != "portNumber" || port.filled("80").args[3] != "localPortNumber=8080,portNumber=80" {
		t.Fatal("port")
	}
	if missingValue([]string{"s3", "cp", "s3://b/"}) != "" {
		t.Fatal("two-part commands stay on the : line")
	}
}

func TestPickSeveralAndRunOnAll(t *testing.T) {
	m := testModel(t)
	ec2 := func(id string) row { return row{id: id, typ: "AWS::EC2::Instance", cells: []string{id}} }
	m.push(&screen{kind: "list", service: "ec2", table: table{cols: []string{"Name"}, rows: []row{ec2("i-1"), ec2("i-2"), ec2("i-3")}}})
	press(m, " ", " ", "a")
	if m.top().kind != "actions" || m.top().item.id != "2 items" {
		t.Fatal("no bulk menu:", m.top().kind)
	}
	var names []string
	for _, a := range m.top().acts {
		names = append(names, a.name)
	}
	if !slices.Contains(names, "Stop") || slices.Contains(names, "Edit") || slices.Contains(names, "Change instance type") {
		t.Fatal(names)
	}
	m.top().cursor = slices.Index(names, "Terminate")
	press(m, "enter")
	if p := m.top().pending; p == nil || !p.a.danger || !strings.Contains(m.top().text, "i-1\n  i-2") || strings.Contains(m.top().text, "i-3") {
		t.Fatal(m.top().text)
	}
}

func TestCostsAndSearchOffer(t *testing.T) {
	var page costPage
	json.Unmarshal([]byte(`{"ResultsByTime":[{"Groups":[{"Keys":["EC2"],"Metrics":{"UnblendedCost":{"Amount":"10"}}}]},
		{"Groups":[{"Keys":["EC2"],"Metrics":{"UnblendedCost":{"Amount":"2"}}},{"Keys":["S3"],"Metrics":{"UnblendedCost":{"Amount":"5.5"}}}]}]}`), &page)
	got := costRows(page, "Service")
	if len(got.rows) != 3 || got.rows[0].cells[1] != "$7.50" || got.rows[1].id != "S3" || got.rows[2].cells[2] != "$10.00" {
		t.Fatalf("%+v", got.rows)
	}
	m := testModel(t)
	for _, c := range "zzz-prod" {
		press(m, string(c))
	}
	if r := m.visible(); len(r) != 1 || r[0].id != "cmd:find zzz-prod" {
		t.Fatal("no offer to search everything", r)
	}
}

func TestStackResourcesOpenAsThemselves(t *testing.T) {
	v := *views["AWS::CloudFormation::Stack"].drill
	item := func(typ, phys string) []any {
		return []any{"Logical", "Logical", "CREATE_COMPLETE", typ, phys, map[string]any{"ResourceType": typ, "PhysicalResourceId": phys}}
	}
	got := v.rows([][]any{item("AWS::Lambda::Function", "fn")}).rows
	if len(got) != 1 || got[0].typ != "AWS::Lambda::Function" || got[0].id != "fn" || got[0].logs == "" || got[0].cells[0] != "Logical" {
		t.Fatalf("%+v", got)
	}
}
