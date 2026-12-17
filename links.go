package main

// Jumping between related things: references found in a resource's properties
// become entries that open the thing they point at.

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

type ref struct{ typ, id string }

var idPrefixes = []struct {
	re  *regexp.Regexp
	typ string
}{
	{regexp.MustCompile(`^i-[0-9a-f]{8,17}$`), "AWS::EC2::Instance"},
	{regexp.MustCompile(`^vol-[0-9a-f]{8,17}$`), "AWS::EC2::Volume"},
	{regexp.MustCompile(`^sg-[0-9a-f]{8,17}$`), "AWS::EC2::SecurityGroup"},
	{regexp.MustCompile(`^subnet-[0-9a-f]{8,17}$`), "AWS::EC2::Subnet"},
	{regexp.MustCompile(`^vpc-[0-9a-f]{8,17}$`), "AWS::EC2::VPC"},
}

// resolve turns an ARN or ID into the resource it names, if we can open it.
// References into another region are left alone: the lookup would fail.
func resolve(key, v, region string) (ref, bool) {
	for _, p := range idPrefixes {
		if p.re.MatchString(v) {
			return ref{p.typ, v}, true
		}
	}
	switch {
	case key == "LogGroup" || key == "LogGroupName":
		return ref{"AWS::Logs::LogGroup", v}, v != ""
	case key == "S3BucketName" || key == "BucketName":
		return ref{"AWS::S3::Bucket", v}, v != ""
	}
	a := strings.SplitN(v, ":", 6)
	if len(a) != 6 || a[0] != "arn" || a[3] != "" && region != "" && a[3] != region {
		return ref{}, false
	}
	service, rest := a[2], a[5]
	last := rest[strings.LastIndex(rest, "/")+1:]
	part := func(prefix string) (string, bool) {
		name, ok := strings.CutPrefix(rest, prefix)
		return name, ok && name != ""
	}
	switch service {
	case "lambda":
		if name, ok := part("function:"); ok {
			name, _, _ = strings.Cut(name, ":")
			return ref{"AWS::Lambda::Function", name}, true
		}
	case "iam":
		if _, ok := part("role/"); ok {
			return ref{"AWS::IAM::Role", last}, true
		}
		if _, ok := part("user/"); ok {
			return ref{"AWS::IAM::User", last}, true
		}
	case "dynamodb":
		if name, ok := part("table/"); ok {
			name, _, _ = strings.Cut(name, "/")
			return ref{"AWS::DynamoDB::Table", name}, true
		}
	case "sqs":
		return ref{"AWS::SQS::Queue", "https://sqs." + a[3] + ".amazonaws.com/" + a[4] + "/" + rest}, true
	case "sns":
		name, _, _ := strings.Cut(rest, ":") // a subscription ARN adds one more part
		return ref{"AWS::SNS::Topic", strings.Join(a[:5], ":") + ":" + name}, true
	case "s3":
		name, _, _ := strings.Cut(rest, "/")
		return ref{"AWS::S3::Bucket", name}, name != ""
	case "kms":
		if _, ok := part("key/"); ok {
			return ref{"AWS::KMS::Key", last}, true
		}
	case "secretsmanager":
		if _, ok := part("secret:"); ok {
			return ref{"AWS::SecretsManager::Secret", v}, true
		}
	case "states":
		if _, ok := part("stateMachine:"); ok {
			return ref{"AWS::StepFunctions::StateMachine", v}, true
		}
	case "logs":
		if name, ok := part("log-group:"); ok {
			return ref{"AWS::Logs::LogGroup", strings.TrimSuffix(name, ":*")}, true
		}
	case "elasticloadbalancing":
		if _, ok := part("loadbalancer/"); ok {
			return ref{"AWS::ElasticLoadBalancingV2::LoadBalancer", v}, true
		}
		if _, ok := part("targetgroup/"); ok {
			return ref{"AWS::ElasticLoadBalancingV2::TargetGroup", v}, true
		}
	case "ecs":
		if name, ok := part("cluster/"); ok {
			return ref{"AWS::ECS::Cluster", name}, true
		}
	case "cloudformation":
		if _, ok := part("stack/"); ok {
			return ref{"AWS::CloudFormation::Stack", v}, true
		}
	}
	return ref{}, false
}

// references are the things a resource's JSON points at, excluding itself.
func references(doc, region, self string) []ref {
	var v any
	if json.Unmarshal([]byte(doc), &v) != nil {
		return nil
	}
	var out []ref
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(k, x[k])
			}
		case []any:
			for _, e := range x {
				walk(key, e)
			}
		case string:
			if r, ok := resolve(key, x, region); ok && r.id != self && !slices.Contains(out, r) && len(out) < 20 {
				out = append(out, r)
			}
		}
	}
	walk("", v)
	return out
}

func shortName(id string) string { return id[strings.LastIndexAny(id, "/:")+1:] }

// kindName is "IAM Role" for "AWS::IAM::Role".
func kindName(typ string) string {
	return strings.ReplaceAll(strings.TrimPrefix(typ, "AWS::"), "::", " ")
}

// linkRow is a row for a resource known only by type and identifier.
func linkRow(typ, id string) row {
	name := shortName(id)
	if typ == "AWS::Logs::LogGroup" {
		name = id
	}
	r := row{id: id, typ: typ, cells: []string{name}, metrics: metricsFor(typ, id, name)}
	r.detail = resourceDetail(typ, id)
	switch typ {
	case "AWS::Lambda::Function":
		r.logs = "/aws/lambda/" + id
		r.metrics = metricsOf("AWS/Lambda", "FunctionName", id, "Invocations:Sum", "Errors:Sum", "Throttles:Sum", "Duration")
	case "AWS::Logs::LogGroup":
		r.logs = id
	case "AWS::CodeBuild::Project":
		r.logs = "/aws/codebuild/" + id
	case "AWS::S3::Bucket":
		r.child = &service{id: "child:s3:" + id, name: id, list: listObjects(id, "")}
	case "AWS::ECS::Cluster":
		r.child = &service{id: "child:ecs:" + name, name: "Services · " + name, list: listECSServices(name)}
	}
	if v, ok := views[typ]; ok && v.drill != nil {
		r.child = &service{id: "child:" + v.drill.name + ":" + id, name: v.drill.name + " · " + name, list: v.drill.list(id)}
	}
	return r
}
