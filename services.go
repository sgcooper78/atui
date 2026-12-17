package main

// What can be browsed. A service is just a function returning rows; the UI
// knows nothing else about it. Changes live in actions.go.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
)

type row struct {
	id    string
	typ   string   // CloudFormation type, "" = no actions
	group string   // home section
	acts  []action // its own menu, in place of the type's
	child *service // what enter opens
	cells []string
	// Panels and resource pages: what enter, e and x do, and the action it stands for.
	open, edit, remove keyFunc
	act                *action
	detail             func(context.Context, aws.Config) (string, error) // enter
	logs               string                                            // log group, "" = none
	metrics            *metricSpec
}

type table struct {
	cols []string
	rows []row
}

type service struct {
	id, name string
	list     func(context.Context, aws.Config) (table, error)
}

var builtins = []service{
	{"lambda", "Lambda functions", listLambda},
	{"ec2", "EC2 instances", listEC2},
	{"logs", "CloudWatch log groups", listLogGroups},
	{"alarms", "CloudWatch alarms", listAlarms},
	{"costs", "Costs (1¢ a look)", listCosts},
	{"health", "Health check", listHealth},
}

// serviceByID resolves a built-in, a view or a CloudFormation type name.
func serviceByID(id string) (service, bool) {
	for _, s := range builtins {
		if s.id == id {
			return s, true
		}
	}
	if id == "AWS::ECS::Cluster" {
		return service{id, "ECS clusters", listECSClusters}, true
	}
	if v, ok := views[id]; ok {
		if id == "AWS::S3::Bucket" {
			return service{id, v.name, listBuckets}, true
		}
		return service{id, v.name, v.list("")}, true
	}
	if rest, ok := strings.CutPrefix(id, "child:"); ok {
		return childService(id, rest)
	}
	if strings.Contains(id, "::") {
		name := strings.ReplaceAll(strings.TrimPrefix(id, "AWS::"), "::", " ")
		return service{id, name, cloudControlList(id)}, true
	}
	return service{}, false
}

// childService rebuilds a list inside an item from its ID, so that a pin saved
// there can be opened from the home page.
func childService(id, rest string) (service, bool) {
	if rel, ok := strings.CutPrefix(rest, "rel#"); ok {
		if f := strings.SplitN(rel, "#", 3); len(f) == 3 {
			for _, v := range append([]view{historyView}, relatedTabs[f[0]]...) {
				if v.name == f[1] {
					s := relatedService(f[0], v, f[2])
					return s, true
				}
			}
		}
		return service{}, false
	}
	kind, parent, ok := strings.Cut(rest, ":")
	if !ok {
		return service{}, false
	}
	switch kind {
	case "s3":
		bucket, prefix, _ := strings.Cut(parent, "/")
		return service{id, parent, listObjects(bucket, prefix)}, true
	case "ecs":
		return service{id, "Services · " + parent, listECSServices(parent)}, true
	case "cost":
		return service{id, "Cost · " + parent, costUsage(parent)}, true
	}
	for _, v := range views {
		if d := v.drill; d != nil && d.name == kind {
			return service{id, d.name + " · " + parent[strings.LastIndexAny(parent, "/:")+1:], d.list(parent)}, true
		}
	}
	return service{}, false
}

func resourceDetail(typ, id string) func(context.Context, aws.Config) (string, error) {
	return func(ctx context.Context, cfg aws.Config) (string, error) { return getResource(ctx, cfg, typ, id) }
}

func pretty(v any) (string, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	return string(b), err
}

func static(v any) func(context.Context, aws.Config) (string, error) {
	return func(context.Context, aws.Config) (string, error) { return pretty(v) }
}

func sortRows(rows []row) {
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(strings.ToLower(a.cells[0]), strings.ToLower(b.cells[0])) })
}

func listLambda(ctx context.Context, cfg aws.Config) (table, error) {
	t := table{cols: []string{"Name", "Runtime", "Memory", "Timeout", "Modified"}}
	p := lambda.NewListFunctionsPaginator(lambda.NewFromConfig(cfg), &lambda.ListFunctionsInput{})
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return t, err
		}
		for _, f := range out.Functions {
			name := aws.ToString(f.FunctionName)
			group := "/aws/lambda/" + name
			if f.LoggingConfig != nil && f.LoggingConfig.LogGroup != nil {
				group = *f.LoggingConfig.LogGroup
			}
			modified, _, _ := strings.Cut(aws.ToString(f.LastModified), "T")
			t.rows = append(t.rows, row{
				id:     name,
				typ:    "AWS::Lambda::Function",
				cells:  []string{name, cmp.Or(string(f.Runtime), "image"), fmt.Sprint(aws.ToInt32(f.MemorySize)), fmt.Sprintf("%ds", aws.ToInt32(f.Timeout)), modified},
				detail: static(f),
				logs:   group,
				metrics: metricsOf("AWS/Lambda", "FunctionName", name,
					"Invocations:Sum", "Errors:Sum", "Throttles:Sum", "Duration", "ConcurrentExecutions:Maximum"),
			})
		}
	}
	sortRows(t.rows)
	return t, nil
}

func listEC2(ctx context.Context, cfg aws.Config) (table, error) {
	t := table{cols: []string{"Name", "Instance", "State", "Type", "Private IP", "Public IP", "AZ"}}
	p := ec2.NewDescribeInstancesPaginator(ec2.NewFromConfig(cfg), &ec2.DescribeInstancesInput{})
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return t, err
		}
		for _, r := range out.Reservations {
			for _, i := range r.Instances {
				id, name, state, az := aws.ToString(i.InstanceId), "", "", ""
				for _, tag := range i.Tags {
					if aws.ToString(tag.Key) == "Name" {
						name = aws.ToString(tag.Value)
					}
				}
				if i.State != nil {
					state = string(i.State.Name)
				}
				if i.Placement != nil {
					az = aws.ToString(i.Placement.AvailabilityZone)
				}
				t.rows = append(t.rows, row{
					id:     id,
					typ:    "AWS::EC2::Instance",
					cells:  []string{name, id, state, string(i.InstanceType), aws.ToString(i.PrivateIpAddress), aws.ToString(i.PublicIpAddress), az},
					detail: static(i),
					metrics: metricsOf("AWS/EC2", "InstanceId", id,
						"CPUUtilization", "NetworkIn:Sum", "NetworkOut:Sum", "StatusCheckFailed:Maximum"),
				})
			}
		}
	}
	sortRows(t.rows)
	return t, nil
}

func listLogGroups(ctx context.Context, cfg aws.Config) (table, error) {
	t := table{cols: []string{"Log group", "Retention", "Stored"}}
	p := cloudwatchlogs.NewDescribeLogGroupsPaginator(cloudwatchlogs.NewFromConfig(cfg), &cloudwatchlogs.DescribeLogGroupsInput{})
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return t, err
		}
		for _, g := range out.LogGroups {
			name, keep := aws.ToString(g.LogGroupName), "forever"
			if g.RetentionInDays != nil {
				keep = fmt.Sprintf("%dd", *g.RetentionInDays)
			}
			t.rows = append(t.rows, row{
				id:     name,
				typ:    "AWS::Logs::LogGroup",
				cells:  []string{name, keep, fmt.Sprintf("%.1f MB", float64(aws.ToInt64(g.StoredBytes))/1e6)},
				detail: static(g),
				logs:   name,
			})
		}
	}
	sortRows(t.rows)
	return t, nil
}

func listAlarms(ctx context.Context, cfg aws.Config) (table, error) {
	t := table{cols: []string{"Alarm", "State", "Metric", "Reason"}}
	p := cloudwatch.NewDescribeAlarmsPaginator(cloudwatch.NewFromConfig(cfg), &cloudwatch.DescribeAlarmsInput{})
	for p.HasMorePages() {
		out, err := p.NextPage(ctx)
		if err != nil {
			return t, err
		}
		for _, a := range out.MetricAlarms {
			name := aws.ToString(a.AlarmName)
			r := row{
				id:     name,
				typ:    "AWS::CloudWatch::Alarm",
				cells:  []string{name, string(a.StateValue), aws.ToString(a.MetricName), aws.ToString(a.StateReason)},
				detail: static(a),
			}
			if len(a.Dimensions) == 1 && a.MetricName != nil {
				stat := cmp.Or(string(a.Statistic), aws.ToString(a.ExtendedStatistic), "Average")
				r.metrics = metricsOf(aws.ToString(a.Namespace), aws.ToString(a.Dimensions[0].Name), aws.ToString(a.Dimensions[0].Value), *a.MetricName+":"+stat)
			}
			t.rows = append(t.rows, r)
		}
		for _, a := range out.CompositeAlarms {
			name := aws.ToString(a.AlarmName)
			t.rows = append(t.rows, row{id: name, typ: "AWS::CloudWatch::CompositeAlarm", cells: []string{name, string(a.StateValue), "(composite)", aws.ToString(a.StateReason)}, detail: static(a)})
		}
	}
	sortRows(t.rows)
	return t, nil
}

// cloudControlList browses any resource type AWS Cloud Control can list.
func cloudControlList(typeName string) func(context.Context, aws.Config) (table, error) {
	return func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Identifier", "Properties"}}
		c := cloudcontrol.NewFromConfig(cfg)
		p := cloudcontrol.NewListResourcesPaginator(c, &cloudcontrol.ListResourcesInput{TypeName: &typeName})
		for p.HasMorePages() {
			out, err := p.NextPage(ctx)
			if err != nil {
				return t, fmt.Errorf("%w\n\nSome types cannot be listed this way (no list support, or they need a parent resource)", err)
			}
			for _, d := range out.ResourceDescriptions {
				id := aws.ToString(d.Identifier)
				r := row{
					id:    id,
					typ:   typeName,
					cells: []string{id, summary(aws.ToString(d.Properties))},
					detail: func(ctx context.Context, cfg aws.Config) (string, error) {
						return getResource(ctx, cfg, typeName, id)
					},
				}
				r.metrics = metricsFor(typeName, id, id)
				t.rows = append(t.rows, r)
			}
		}
		sortRows(t.rows)
		return t, nil
	}
}

// getResource is a resource's current properties as indented JSON.
func getResource(ctx context.Context, cfg aws.Config, typeName, id string) (string, error) {
	out, err := cloudcontrol.NewFromConfig(cfg).GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: &typeName, Identifier: &id})
	if err != nil {
		return "", err
	}
	var b bytes.Buffer // Indent keeps numbers exactly as AWS sent them
	err = json.Indent(&b, []byte(aws.ToString(out.ResourceDescription.Properties)), "", "  ")
	return b.String(), err
}

// createType is the resource type that "n" creates on a service's list.
var createType = map[string]string{
	"lambda": "AWS::Lambda::Function", "ec2": "AWS::EC2::Instance",
	"logs": "AWS::Logs::LogGroup", "alarms": "AWS::CloudWatch::Alarm",
}

// listBuckets is the bucket view with each row opening the object browser.
func listBuckets(ctx context.Context, cfg aws.Config) (table, error) {
	t, err := views["AWS::S3::Bucket"].list("")(ctx, cfg)
	for i, r := range t.rows {
		t.rows[i].child = &service{id: "child:s3:" + r.id, name: r.id, list: listObjects(r.id, "")}
	}
	return t, err
}

// summary turns a properties JSON object into "key=value" pairs of its scalars.
func summary(props string) string {
	var m map[string]any
	if json.Unmarshal([]byte(props), &m) != nil {
		return ""
	}
	var parts []string
	for k, v := range m {
		switch v.(type) {
		case string, float64, bool:
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	slices.Sort(parts)
	return strings.Join(parts, "  ")
}

// listTypes is every resource type the generic browser may be able to open.
func listTypes(ctx context.Context, cfg aws.Config) ([]string, error) {
	c := cloudformation.NewFromConfig(cfg)
	var names []string
	// ListTypes filters on one provisioning type at a time.
	for _, prov := range []cfntypes.ProvisioningType{cfntypes.ProvisioningTypeFullyMutable, cfntypes.ProvisioningTypeImmutable} {
		p := cloudformation.NewListTypesPaginator(c, &cloudformation.ListTypesInput{
			Type: cfntypes.RegistryTypeResource, Visibility: cfntypes.VisibilityPublic, ProvisioningType: prov,
			Filters: &cfntypes.TypeFilters{Category: cfntypes.CategoryAwsTypes},
		})
		for p.HasMorePages() {
			out, err := p.NextPage(ctx)
			if err != nil {
				return nil, err
			}
			for _, s := range out.TypeSummaries {
				names = append(names, aws.ToString(s.TypeName))
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
