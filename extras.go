package main

// Clipboard, the web console, CSV export, one list across all regions, change
// history and a health check.

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	tea "github.com/charmbracelet/bubbletea"
)

// ---- clipboard ----

var clipboards = [][]string{{"pbcopy"}, {"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"xsel", "-ib"}}

func toClipboard(text string) error {
	for _, c := range clipboards {
		if _, err := exec.LookPath(c[0]); err == nil {
			cmd := exec.Command(c[0], c[1:]...)
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
	}
	return fmt.Errorf("no clipboard tool found (install wl-clipboard or xclip)")
}

// copySelected copies the text on screen, or else the selected item's ID.
func (m *model) copySelected() {
	s, what, text := m.top(), "", ""
	if s.kind == "text" && s.charts == nil {
		what, text = "the text", s.text
	} else if r, ok := m.selected(); ok {
		if s.kind == "panel" && s.item != nil {
			r = *s.item
		}
		what, text = r.id, r.id
	}
	if text == "" {
		return
	}
	if err := toClipboard(text); err != nil {
		m.status = "could not copy: " + err.Error()
		return
	}
	m.status = "copied " + what
}

// ---- web console ----

// consolePages are "service/page#fragment" per type; %s is the escaped ID.
var consolePages = map[string]string{
	"AWS::Lambda::Function":            "lambda/home#/functions/%s",
	"AWS::EC2::Instance":               "ec2/home#InstanceDetails:instanceId=%s",
	"AWS::EC2::Volume":                 "ec2/home#VolumeDetails:volumeId=%s",
	"AWS::EC2::SecurityGroup":          "ec2/home#SecurityGroup:groupId=%s",
	"AWS::EC2::VPC":                    "vpcconsole/home#VpcDetails:VpcId=%s",
	"AWS::EC2::Subnet":                 "vpcconsole/home#SubnetDetails:subnetId=%s",
	"AWS::S3::Bucket":                  "s3/buckets/%s",
	"AWS::DynamoDB::Table":             "dynamodbv2/home#table?name=%s",
	"AWS::RDS::DBInstance":             "rds/home#database:id=%s",
	"AWS::IAM::Role":                   "iam/home#/roles/details/%s",
	"AWS::IAM::User":                   "iam/home#/users/details/%s",
	"AWS::CloudFormation::Stack":       "cloudformation/home#/stacks/stackinfo?stackId=%s",
	"AWS::StepFunctions::StateMachine": "states/home#/statemachines/view/%s",
	"AWS::SQS::Queue":                  "sqs/v3/home#/queues/%s",
	"AWS::SNS::Topic":                  "sns/v3/home#/topic/%s",
	"AWS::CloudWatch::Alarm":           "cloudwatch/home#alarmsV2:alarm/%s",
	"AWS::Logs::LogGroup":              "cloudwatch/home#logsV2:log-groups/log-group/%s",
	"AWS::ECS::Cluster":                "ecs/v2/clusters/%s",
	"AWS::EKS::Cluster":                "eks/home#/clusters/%s",
	"AWS::CloudFront::Distribution":    "cloudfront/v3/home#/distributions/%s",
	"AWS::Route53::HostedZone":         "route53/v2/hostedzones#ListRecordSets/%s",
	"AWS::SecretsManager::Secret":      "secretsmanager/secret?name=%s",
	"AWS::SSM::Parameter":              "systems-manager/parameters/%s/description",
	"AWS::KMS::Key":                    "kms/home#/kms/keys/%s",
	"AWS::CodePipeline::Pipeline":      "codesuite/codepipeline/pipelines/%s/view",
	"AWS::CodeBuild::Project":          "codesuite/codebuild/projects/%s",
}

// consoleURL is the web page for a resource; unknown types go to the console home.
func consoleURL(typ, id, region string) string {
	base := "https://" + region + ".console.aws.amazon.com/"
	page, ok := consolePages[typ]
	if !ok {
		return base + "console/home?region=" + region
	}
	switch typ {
	case "AWS::SecretsManager::Secret": // ARN ends "name-AbC123"
		name := id[strings.LastIndex(id, ":")+1:]
		if i := strings.LastIndex(name, "-"); i > 0 && strings.HasPrefix(id, "arn:") {
			name = name[:i]
		}
		id = name
	case "AWS::Route53::HostedZone":
		id = shortName(id)
	}
	escaped := url.QueryEscape(id)
	if typ == "AWS::Logs::LogGroup" { // the console wants "/" double-escaped
		escaped = strings.ReplaceAll(url.QueryEscape(escaped), "%", "$")
	}
	path, frag, hasFrag := strings.Cut(fmt.Sprintf(page, escaped), "#")
	out := base + path
	if strings.Contains(out, "?") {
		out += "&region=" + region
	} else {
		out += "?region=" + region
	}
	if hasFrag {
		out += "#" + frag
	}
	return out
}

func (m *model) openConsole() tea.Cmd {
	s := m.top()
	r, ok := m.selected()
	if s.item != nil {
		r, ok = *s.item, true
	}
	if !ok {
		return nil
	}
	profile, region, load := m.set.Profile, m.set.Region, m.loadConfig
	cfg, err := load(context.Background(), profile, region)
	if err != nil {
		m.status = "could not open: " + err.Error()
		return nil
	}
	link := consoleURL(r.typ, r.id, cfg.Region)
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	if err := exec.Command(opener, link).Start(); err != nil {
		m.status = link // no browser here; show it instead
		return nil
	}
	m.status = "opened " + link
	return nil
}

// ---- CSV ----

func toCSV(cols []string, rows []row) string {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	w.Write(cols)
	for _, r := range rows {
		cells := make([]string, len(r.cells))
		for i, c := range r.cells {
			// AWS names are untrusted: a leading = would run as a formula in a spreadsheet.
			if c != "" && strings.ContainsRune("=+-@\t\r", rune(c[0])) && c != "-" {
				c = "'" + c
			}
			cells[i] = c
		}
		w.Write(cells)
	}
	w.Flush()
	return b.String()
}

// ---- all regions ----

// global services list the same thing from every region.
var global = []string{"AWS::S3::Bucket", "AWS::IAM::Role", "AWS::IAM::User", "AWS::Route53::HostedZone", "AWS::CloudFront::Distribution", "accounts", "costs"}

func (m *model) allRegions() tea.Cmd {
	s := m.top()
	svc, ok := serviceByID(s.service)
	switch {
	case s.kind != "list" || !ok || strings.HasPrefix(s.service, "child:"):
		m.status = "all regions works on a service's list"
		return nil
	case slices.Contains(global, s.service):
		m.status = svc.name + " is the same in every region"
		return nil
	}
	return m.push(&screen{title: svc.name + " · all regions", kind: "panel", load: func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
		var (
			mu      sync.Mutex
			wg      sync.WaitGroup
			found   = map[string]table{}
			skipped []string
		)
		slots := make(chan struct{}, 8)
		for _, region := range regions {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				at := cfg
				at.Region = region
				c, cancel := context.WithTimeout(ctx, 40*time.Second)
				defer cancel()
				t, err := svc.list(c, at)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					skipped = append(skipped, region)
					return
				}
				found[region] = t
			}()
		}
		wg.Wait()
		var out table
		for _, region := range regions {
			t := found[region]
			if len(out.cols) == 0 && len(t.cols) > 0 {
				out.cols = append([]string{"Region"}, t.cols...)
			}
			for _, r := range t.rows {
				out.rows = append(out.rows, row{id: r.id, cells: append([]string{region}, r.cells...),
					// Opening switches to that region, so actions go to the right place.
					open: func(m *model) tea.Cmd {
						cmd := m.pickRegion(region)
						m.top().want = r.id
						return cmd
					}})
			}
		}
		if len(out.cols) == 0 {
			return result{}, fmt.Errorf("no region could be read")
		}
		if len(skipped) > 0 {
			slices.Sort(skipped)
			cells := make([]string, len(out.cols))
			cells[0], cells[1] = "(skipped)", fmt.Sprintf("%d regions not enabled or not allowed: %s", len(skipped), strings.Join(skipped, " "))
			out.rows = append(out.rows, row{id: "skipped", cells: cells})
		}
		return result{table: out}, nil
	}})
}

// ---- change history ----

// historyView is what CloudTrail recorded about a resource in the last 90 days.
var historyView = view{name: "History", newest: true, cmd: "cloudtrail lookup-events --lookup-attributes AttributeKey=ResourceName,AttributeValue=$NAME --max-items 50",
	path: "Events", id: "EventId", cols: []string{"When=EventTime", "Event=EventName", "By=Username", "Source=EventSource"}}

// ---- health ----

// searchTotals is one number per resource for a metric over the last day.
func searchTotals(ctx context.Context, cfg aws.Config, expression string) (map[string]float64, error) {
	end := time.Now()
	start := end.Add(-24 * time.Hour)
	out := map[string]float64{}
	p := cloudwatch.NewGetMetricDataPaginator(cloudwatch.NewFromConfig(cfg), &cloudwatch.GetMetricDataInput{
		StartTime: &start, EndTime: &end,
		// Without the label, a lone result is named after the metric, not the resource.
		MetricDataQueries: []cwtypes.MetricDataQuery{{Id: aws.String("s"), Expression: &expression, Label: aws.String("${PROP('Dim.FunctionName')}")}},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range page.MetricDataResults {
			for _, v := range r.Values {
				out[aws.ToString(r.Label)] = max(out[aws.ToString(r.Label)], v)
			}
		}
	}
	return out, nil
}

func problem(r row, what, detail string) row {
	r.cells = []string{what, r.cells[0], detail}
	return r
}

// listHealth gathers what looks broken right now.
func listHealth(ctx context.Context, cfg aws.Config) (table, error) {
	checks := map[string]func() ([]row, error){
		"alarms": func() (out []row, err error) {
			t, err := listAlarms(ctx, cfg)
			for _, r := range t.rows {
				if r.cells[1] == "ALARM" {
					out = append(out, problem(linkRow(r.typ, r.id), "Alarm firing", oneLine(r.cells[3])))
				}
			}
			return out, err
		},
		"stacks": func() (out []row, err error) {
			var stacks []struct{ StackId, StackName, StackStatus, StackStatusReason string }
			err = awsJSON(ctx, cfg, &stacks, "cloudformation", "describe-stacks", "--query", "Stacks")
			for _, s := range stacks {
				if strings.Contains(s.StackStatus, "FAILED") || strings.Contains(s.StackStatus, "ROLLBACK_COMPLETE") {
					r := linkRow("AWS::CloudFormation::Stack", s.StackId)
					r.cells[0] = s.StackName
					out = append(out, problem(r, "Stack failed", s.StackStatus+" "+oneLine(s.StackStatusReason)))
				}
			}
			return out, err
		},
		"Lambda errors": func() (out []row, err error) {
			totals, err := searchTotals(ctx, cfg, `SEARCH('{AWS/Lambda,FunctionName} MetricName="Errors"', 'Sum', 86400)`)
			for name, n := range totals {
				if n > 0 {
					out = append(out, problem(linkRow("AWS::Lambda::Function", name), "Function errors", fmt.Sprintf("%.0f errors in the last day", n)))
				}
			}
			return out, err
		},
		"dead-letter queues": func() (out []row, err error) {
			var urls []string
			if err = awsJSON(ctx, cfg, &urls, "sqs", "list-queues", "--query", "QueueUrls"); err != nil {
				return nil, err
			}
			for _, u := range urls {
				name := strings.ToLower(shortName(u))
				if !strings.Contains(name, "dlq") && !strings.Contains(name, "dead") {
					continue
				}
				var n string
				if err = awsJSON(ctx, cfg, &n, "sqs", "get-queue-attributes", "--queue-url", u, "--attribute-names", "ApproximateNumberOfMessages", "--query", "Attributes.ApproximateNumberOfMessages"); err != nil {
					return out, err
				}
				if n != "" && n != "0" {
					out = append(out, problem(linkRow("AWS::SQS::Queue", u), "Dead letters", n+" messages waiting"))
				}
			}
			return out, nil
		},
		"ECS services": func() (out []row, err error) {
			clusters, err := listECSClusters(ctx, cfg)
			for _, c := range clusters.rows {
				services, err := listECSServices(c.id)(ctx, cfg)
				if err != nil {
					return out, err
				}
				for _, s := range services.rows {
					if s.cells[2] != s.cells[3] {
						r := linkRow("AWS::ECS::Cluster", c.id)
						r.cells[0] = c.id + " / " + s.id
						r.id += "/" + s.id
						out = append(out, problem(r, "Service short of tasks", s.cells[3]+" of "+s.cells[2]+" running"))
					}
				}
			}
			return out, err
		},
	}

	t := table{cols: []string{"Problem", "Resource", "Detail"}}
	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed []string
	)
	for name, check := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := check()
			mu.Lock()
			defer mu.Unlock()
			t.rows = append(t.rows, rows...)
			if err != nil {
				failed = append(failed, name)
			}
		}()
	}
	wg.Wait()
	slices.SortFunc(t.rows, func(a, b row) int { return strings.Compare(a.cells[0]+a.cells[1], b.cells[0]+b.cells[1]) })
	if len(failed) > 0 {
		slices.Sort(failed)
		t.rows = append(t.rows, row{id: "unchecked", cells: []string{"Could not check", strings.Join(failed, ", "), "no access, or not available here"}})
	} else if len(t.rows) == 0 {
		t.rows = []row{{id: "ok", cells: []string{"All clear", "-", "no alarms, failed stacks, function errors, dead letters or short services"}}}
	}
	return t, nil
}
