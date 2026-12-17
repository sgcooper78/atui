package main

// The ":" line. A shortcut if it is one, otherwise an aws CLI command.

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Jump targets: ":<alias>" opens that list.
var aliases = map[string]string{
	"lambda": "lambda", "ec2": "ec2", "logs": "logs", "alarms": "alarms",
	"s3": "AWS::S3::Bucket", "dynamodb": "AWS::DynamoDB::Table", "ddb": "AWS::DynamoDB::Table",
	"rds": "AWS::RDS::DBInstance", "aurora": "AWS::RDS::DBCluster", "redshift": "AWS::Redshift::Cluster",
	"ecs": "AWS::ECS::Cluster", "eks": "AWS::EKS::Cluster", "ecr": "AWS::ECR::Repository",
	"sqs": "AWS::SQS::Queue", "sns": "AWS::SNS::Topic", "sfn": "AWS::StepFunctions::StateMachine",
	"events": "AWS::Events::Rule", "apigw": "AWS::ApiGateway::RestApi", "cloudfront": "AWS::CloudFront::Distribution",
	"r53": "AWS::Route53::HostedZone", "roles": "AWS::IAM::Role", "users": "AWS::IAM::User",
	"secrets": "AWS::SecretsManager::Secret", "params": "AWS::SSM::Parameter", "kms": "AWS::KMS::Key",
	"cfn": "AWS::CloudFormation::Stack", "pipelines": "AWS::CodePipeline::Pipeline", "builds": "AWS::CodeBuild::Project",
	"vpc": "AWS::EC2::VPC", "sg": "AWS::EC2::SecurityGroup", "ebs": "AWS::EC2::Volume",
	"asg": "AWS::AutoScaling::AutoScalingGroup", "elb": "AWS::ElasticLoadBalancingV2::LoadBalancer",
	"tg": "AWS::ElasticLoadBalancingV2::TargetGroup", "cognito": "AWS::Cognito::UserPool",
	"elasticache": "elasticache", "opensearch": "opensearch", "efs": "AWS::EFS::FileSystem", "backup": "backup",
	"athena": "athena", "glue": "glue", "snapshots": "snapshots", "amis": "amis", "beanstalk": "beanstalk",
	"apprunner": "apprunner", "batch": "batch", "subnets": "AWS::EC2::Subnet", "eips": "eips", "nat": "AWS::EC2::NatGateway",
	"kinesis": "AWS::Kinesis::Stream", "firehose": "AWS::KinesisFirehose::DeliveryStream", "acm": "certificates",
	"layers": "layers", "lightsail": "lightsail", "httpapis": "AWS::ApiGatewayV2::Api", "appsync": "appsync",
	"ses": "AWS::SES::EmailIdentity", "schedules": "schedules", "codedeploy": "codedeploy",
	"costs": "costs", "health": "health", "accounts": "accounts", "dashboards": "dashboards", "trails": "trails", "amplify": "amplify",
}

var verbs = []string{"region", "profile", "range", "home", "types", "find", "login", "help", "quit"}

// Lines carrying secrets are run but never written to the history file.
var secretArg = regexp.MustCompile(`(?i)secret|password|passwd|token|--value|--cli-input|private-key|key-material|plaintext|environment`)

func (m *model) addHistory(line string) {
	line = strings.TrimSpace(line)
	if line == "" || secretArg.MatchString(line) {
		return
	}
	h := append(slices.DeleteFunc(m.set.History, func(v string) bool { return v == line }), line)
	m.set.History = h[max(0, len(h)-50):]
	m.save()
}

func (m *model) setWindow(i int) {
	m.window, m.set.Range = i, short(windows[i])
	m.save()
}

var regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)

// completions are the whole lines the typed text could become.
func completions(line string) []string {
	verb, arg, hasArg := strings.Cut(line, " ")
	var all []string
	switch {
	case !hasArg:
		all, arg = append(slices.Sorted(maps.Keys(aliases)), verbs...), verb
		slices.Sort(all)
	case verb == "region":
		all = regions
	case verb == "profile":
		all = listProfiles()
	case verb == "range":
		for _, w := range windows {
			all = append(all, short(w))
		}
	}
	var out []string
	for _, c := range all {
		if strings.HasPrefix(c, arg) && c != arg {
			if hasArg {
				c = verb + " " + c
			}
			out = append(out, c)
		}
	}
	return out
}

// jump leaves whatever is open and shows a service from the top.
func (m *model) jump(id string) tea.Cmd {
	s, ok := serviceByID(id)
	if !ok {
		return nil
	}
	m.resetHome()
	return m.openService(s)
}

func (m *model) runLine(line string) tea.Cmd {
	line = strings.TrimSpace(line)
	words := strings.Fields(line)
	switch {
	case len(words) == 0:
		return nil
	case strings.HasPrefix(line, "AWS::") && len(words) == 1:
		return m.jump(line)
	}
	verb, arg := words[0], strings.Join(words[1:], " ")
	// "ec2" jumps, but "ec2 describe-instances" is a CLI command.
	if id, ok := aliases[verb]; ok && arg == "" {
		return m.jump(id)
	}
	switch verb {
	case "region":
		if arg == "" {
			return m.openPicker("regions")
		}
		if !regionName.MatchString(arg) {
			m.status = "not a region: " + arg
			return nil
		}
		return m.pickRegion(arg)
	case "profile":
		if arg == "" {
			return m.openPicker("profiles")
		}
		if !slices.Contains(listProfiles(), arg) {
			m.status = "no profile named " + arg
			return nil
		}
		return m.switchTo(arg, m.set.Regions[arg])
	case "range":
		for i, w := range windows {
			if short(w) != arg {
				continue
			}
			m.setWindow(i)
			if m.top().windowed {
				return m.fetch(m.top())
			}
			return nil
		}
		m.status = "range is one of: 15m, 1h, 3h, 12h, 1d, 3d, 7d"
		return nil
	case "home":
		m.resetHome()
		return nil
	case "types":
		m.resetHome()
		return m.openTypes()
	case "find":
		if arg == "" {
			return m.ask("Find in every service", "", func(m *model, v string) tea.Cmd { return m.runLine("find " + v) })
		}
		m.resetHome()
		return m.find(arg)
	case "login":
		return m.login()
	case "help":
		if arg == "" {
			return m.push(&screen{title: "help", kind: "help"})
		}
	case "quit", "q":
		return tea.Quit
	}
	return m.shell(line)
}
