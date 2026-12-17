package main

// Everything that changes things. Two mechanisms cover it:
//   - Cloud Control create / edit / delete, for any resource type
//   - the aws CLI, for type-specific verbs (the table below) and the ":" line

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	tea "github.com/charmbracelet/bubbletea"
)

type action struct {
	name string
	args []string // aws CLI arguments; $ID and $INPUT are substituted
	// input, when set, is edited in $EDITOR first and becomes $INPUT.
	input string
	// template fetches the editor text instead; an unchanged result cancels.
	template func(context.Context, aws.Config) (string, error)
	// sdk replaces args for the Cloud Control operations.
	sdk     func(ctx context.Context, cfg aws.Config, original, input string) (string, error)
	preview func(original, input string) (string, error)

	safe        bool    // reads only: no confirmation
	danger      bool    // destructive: confirm by typing the action name
	prompt      bool    // put the command on the ":" line to be completed
	interactive bool    // takes over the terminal
	form        keyFunc // a form instead of the editor
}

func cli(name string, args ...string) action { return action{name: name, args: args} }

func (a action) reads() action  { a.safe = true; return a }
func (a action) bad() action    { a.danger = true; return a }
func (a action) finish() action { a.prompt = true; return a }
func (a action) live() action   { a.interactive = true; return a }
func (a action) with(input string) action {
	a.input = input
	return a
}

// Verbs per CloudFormation type. Add a line here to add a button. $ID is the
// resource's Cloud Control identifier, $NAME its last "/" or ":" segment.
// reads() skips confirmation, bad() demands the action's name, finish() leaves
// the command on the ":" line to complete, live() takes over the terminal.
var typeActions = map[string][]action{
	"AWS::Lambda::Function": {
		cli("Invoke", "lambda", "invoke", "--function-name", "$ID", "--cli-binary-format", "raw-in-base64-out", "--payload", "$INPUT", "/dev/stdout").with("{}\n"),
		cli("Tail logs live", "logs", "tail", "/aws/lambda/$ID", "--follow").live(),
		cli("Set memory (MB)", "lambda", "update-function-configuration", "--function-name", "$ID", "--memory-size").finish(),
		cli("Set timeout (seconds)", "lambda", "update-function-configuration", "--function-name", "$ID", "--timeout").finish(),
		cli("List versions", "lambda", "list-versions-by-function", "--function-name", "$ID").reads(),
		cli("Publish version", "lambda", "publish-version", "--function-name", "$ID"),
		cli("List triggers", "lambda", "list-event-source-mappings", "--function-name", "$ID").reads(),
	},
	"AWS::EC2::Instance": {
		cli("Connect (SSM session)", "ssm", "start-session", "--target", "$ID").live(),
		cli("Port forward (SSM)", "ssm", "start-session", "--target", "$ID", "--document-name", "AWS-StartPortForwardingSession", "--parameters", "localPortNumber=8080,portNumber=").finish(),
		cli("Run a shell command (SSM)", "ssm", "send-command", "--instance-ids", "$ID", "--document-name", "AWS-RunShellScript", "--parameters").finish(),
		cli("Command results (SSM)", "ssm", "list-command-invocations", "--instance-id", "$ID", "--details").reads(),
		cli("Start", "ec2", "start-instances", "--instance-ids", "$ID"),
		cli("Stop", "ec2", "stop-instances", "--instance-ids", "$ID"),
		cli("Reboot", "ec2", "reboot-instances", "--instance-ids", "$ID"),
		cli("Terminate", "ec2", "terminate-instances", "--instance-ids", "$ID").bad(),
		cli("Console output", "ec2", "get-console-output", "--instance-id", "$ID", "--latest", "--output", "text").reads(),
		cli("Status checks", "ec2", "describe-instance-status", "--instance-ids", "$ID", "--include-all-instances").reads(),
		cli("Change instance type", "ec2", "modify-instance-attribute", "--instance-id", "$ID", "--instance-type").finish(),
		cli("Create image (AMI)", "ec2", "create-image", "--instance-id", "$ID", "--name").finish(),
		cli("Add tag", "ec2", "create-tags", "--resources", "$ID", "--tags").finish(),
	},
	"AWS::EC2::Volume": {
		cli("Create snapshot", "ec2", "create-snapshot", "--volume-id", "$ID"),
		cli("Resize (GiB)", "ec2", "modify-volume", "--volume-id", "$ID", "--size").finish(),
	},
	"AWS::EC2::SecurityGroup": {
		cli("Show rules", "ec2", "describe-security-group-rules", "--filters", "Name=group-id,Values=$ID", "--output", "table").reads(),
		cli("Add inbound rule", "ec2", "authorize-security-group-ingress", "--group-id", "$ID", "--ip-permissions").finish(),
		cli("Remove inbound rule", "ec2", "revoke-security-group-ingress", "--group-id", "$ID", "--security-group-rule-ids").finish(),
	},
	"AWS::AutoScaling::AutoScalingGroup": {
		cli("Set desired capacity", "autoscaling", "set-desired-capacity", "--auto-scaling-group-name", "$ID", "--desired-capacity").finish(),
		cli("Activity", "autoscaling", "describe-scaling-activities", "--auto-scaling-group-name", "$ID", "--max-items", "30").reads(),
		cli("Instance refresh", "autoscaling", "start-instance-refresh", "--auto-scaling-group-name", "$ID"),
	},
	"AWS::ElasticLoadBalancingV2::LoadBalancer": {
		cli("Listeners", "elbv2", "describe-listeners", "--load-balancer-arn", "$ID").reads(),
	},
	"AWS::ElasticLoadBalancingV2::TargetGroup": {
		cli("Target health", "elbv2", "describe-target-health", "--target-group-arn", "$ID", "--output", "table").reads(),
		cli("Deregister target", "elbv2", "deregister-targets", "--target-group-arn", "$ID", "--targets").finish(),
	},
	"AWS::RDS::DBInstance": {
		cli("Start", "rds", "start-db-instance", "--db-instance-identifier", "$ID"),
		cli("Stop", "rds", "stop-db-instance", "--db-instance-identifier", "$ID"),
		cli("Reboot", "rds", "reboot-db-instance", "--db-instance-identifier", "$ID"),
		cli("Create snapshot", "rds", "create-db-snapshot", "--db-instance-identifier", "$ID", "--db-snapshot-identifier").finish(),
		cli("Recent events", "rds", "describe-events", "--source-type", "db-instance", "--source-identifier", "$ID", "--duration", "10080").reads(),
		cli("Log files", "rds", "describe-db-log-files", "--db-instance-identifier", "$ID").reads(),
	},
	"AWS::RDS::DBCluster": {
		cli("Start", "rds", "start-db-cluster", "--db-cluster-identifier", "$ID"),
		cli("Stop", "rds", "stop-db-cluster", "--db-cluster-identifier", "$ID"),
		cli("Failover", "rds", "failover-db-cluster", "--db-cluster-identifier", "$ID"),
		cli("Create snapshot", "rds", "create-db-cluster-snapshot", "--db-cluster-identifier", "$ID", "--db-cluster-snapshot-identifier").finish(),
	},
	"AWS::Redshift::Cluster": {
		cli("Pause", "redshift", "pause-cluster", "--cluster-identifier", "$ID"),
		cli("Resume", "redshift", "resume-cluster", "--cluster-identifier", "$ID"),
		cli("Reboot", "redshift", "reboot-cluster", "--cluster-identifier", "$ID"),
	},
	"AWS::ECS::Cluster": {
		cli("List services", "ecs", "list-services", "--cluster", "$ID").reads(),
		cli("List tasks", "ecs", "list-tasks", "--cluster", "$ID").reads(),
		cli("Describe a service", "ecs", "describe-services", "--cluster", "$ID", "--services").finish(),
		cli("Scale a service", "ecs", "update-service", "--cluster", "$ID", "--desired-count", "1", "--service").finish(),
		cli("Redeploy a service", "ecs", "update-service", "--cluster", "$ID", "--force-new-deployment", "--service").finish(),
		cli("Stop a task", "ecs", "stop-task", "--cluster", "$ID", "--task").finish(),
		cli("Shell into a task (ECS Exec)", "ecs", "execute-command", "--cluster", "$ID", "--interactive", "--command", "/bin/sh", "--task").finish(),
	},
	"AWS::EKS::Cluster": {
		cli("Add to kubeconfig", "eks", "update-kubeconfig", "--name", "$ID"),
		cli("List node groups", "eks", "list-nodegroups", "--cluster-name", "$ID").reads(),
		cli("Scale a node group", "eks", "update-nodegroup-config", "--cluster-name", "$ID", "--scaling-config", "minSize=1,maxSize=3,desiredSize=2", "--nodegroup-name").finish(),
		cli("List add-ons", "eks", "list-addons", "--cluster-name", "$ID").reads(),
	},
	"AWS::ECR::Repository": {
		cli("List images", "ecr", "describe-images", "--repository-name", "$ID", "--output", "table").reads(),
		cli("Delete image", "ecr", "batch-delete-image", "--repository-name", "$ID", "--image-ids").finish(),
		cli("Scan image", "ecr", "start-image-scan", "--repository-name", "$ID", "--image-id").finish(),
	},
	"AWS::S3::Bucket": {
		cli("List objects", "s3", "ls", "s3://$ID/").reads(),
		cli("List all objects (recursive)", "s3", "ls", "s3://$ID/", "--recursive", "--human-readable", "--summarize").reads(),
		cli("Copy (download / upload)", "s3", "cp", "s3://$ID/").finish(),
		cli("Sync a folder", "s3", "sync", "s3://$ID/").finish(),
		cli("Delete objects", "s3", "rm", "s3://$ID/").finish(),
		cli("Temporary download link", "s3", "presign", "s3://$ID/").finish(),
	},
	"AWS::DynamoDB::Table": {
		cli("Scan 25 items", "dynamodb", "scan", "--table-name", "$ID", "--max-items", "25").reads(),
		cli("Get item", "dynamodb", "get-item", "--table-name", "$ID", "--key", "$INPUT").with("{\n  \"pk\": {\"S\": \"\"}\n}\n"),
		cli("Put item", "dynamodb", "put-item", "--table-name", "$ID", "--item", "$INPUT").with("{\n  \"pk\": {\"S\": \"\"}\n}\n"),
		cli("Delete item", "dynamodb", "delete-item", "--table-name", "$ID", "--key", "$INPUT").with("{\n  \"pk\": {\"S\": \"\"}\n}\n"),
		cli("Create backup", "dynamodb", "create-backup", "--table-name", "$ID", "--backup-name").finish(),
	},
	"AWS::SQS::Queue": {
		cli("Send message", "sqs", "send-message", "--queue-url", "$ID", "--message-body", "$INPUT").with("{}\n"),
		cli("Receive messages", "sqs", "receive-message", "--queue-url", "$ID", "--max-number-of-messages", "10"),
		cli("Message counts", "sqs", "get-queue-attributes", "--queue-url", "$ID", "--attribute-names", "All").reads(),
		cli("Purge", "sqs", "purge-queue", "--queue-url", "$ID").bad(),
	},
	"AWS::SNS::Topic": {
		cli("Publish", "sns", "publish", "--topic-arn", "$ID", "--message", "$INPUT").with("hello\n"),
		cli("Subscriptions", "sns", "list-subscriptions-by-topic", "--topic-arn", "$ID").reads(),
		cli("Subscribe", "sns", "subscribe", "--topic-arn", "$ID", "--protocol", "email", "--notification-endpoint").finish(),
	},
	"AWS::StepFunctions::StateMachine": {
		cli("Start execution", "stepfunctions", "start-execution", "--state-machine-arn", "$ID", "--input", "$INPUT").with("{}\n"),
		cli("List executions", "stepfunctions", "list-executions", "--state-machine-arn", "$ID", "--max-items", "30", "--output", "table").reads(),
	},
	"AWS::Events::Rule": {
		cli("Enable", "events", "enable-rule", "--name", "$NAME"),
		cli("Disable", "events", "disable-rule", "--name", "$NAME"),
		cli("Targets", "events", "list-targets-by-rule", "--rule", "$NAME").reads(),
	},
	"AWS::CloudFormation::Stack": {
		cli("Events", "cloudformation", "describe-stack-events", "--stack-name", "$ID", "--max-items", "50", "--output", "table").reads(),
		cli("Resources", "cloudformation", "list-stack-resources", "--stack-name", "$ID", "--output", "table").reads(),
		cli("Outputs and parameters", "cloudformation", "describe-stacks", "--stack-name", "$ID").reads(),
		cli("Template", "cloudformation", "get-template", "--stack-name", "$ID").reads(),
		cli("Detect drift", "cloudformation", "detect-stack-drift", "--stack-name", "$ID"),
		cli("Cancel update", "cloudformation", "cancel-update-stack", "--stack-name", "$ID"),
	},
	"AWS::CodePipeline::Pipeline": {
		cli("State", "codepipeline", "get-pipeline-state", "--name", "$ID").reads(),
		cli("Start", "codepipeline", "start-pipeline-execution", "--name", "$ID"),
	},
	"AWS::CodeBuild::Project": {
		cli("Start build", "codebuild", "start-build", "--project-name", "$ID"),
		cli("List builds", "codebuild", "list-builds-for-project", "--project-name", "$ID").reads(),
	},
	"AWS::SecretsManager::Secret": {
		cli("Reveal value", "secretsmanager", "get-secret-value", "--secret-id", "$ID"),
		cli("Rotate now", "secretsmanager", "rotate-secret", "--secret-id", "$ID"),
	},
	"AWS::SSM::Parameter": {
		cli("Reveal value", "ssm", "get-parameter", "--name", "$ID", "--with-decryption"),
		cli("History", "ssm", "get-parameter-history", "--name", "$ID").reads(),
	},
	"AWS::KMS::Key": {
		cli("Enable", "kms", "enable-key", "--key-id", "$ID"),
		cli("Disable", "kms", "disable-key", "--key-id", "$ID"),
		cli("Schedule deletion", "kms", "schedule-key-deletion", "--key-id", "$ID", "--pending-window-in-days", "30").bad(),
	},
	"AWS::IAM::Role": {
		cli("Attached policies", "iam", "list-attached-role-policies", "--role-name", "$ID").reads(),
		cli("Inline policies", "iam", "list-role-policies", "--role-name", "$ID").reads(),
		cli("Attach policy", "iam", "attach-role-policy", "--role-name", "$ID", "--policy-arn").finish(),
		cli("Detach policy", "iam", "detach-role-policy", "--role-name", "$ID", "--policy-arn").finish(),
	},
	"AWS::IAM::User": {
		cli("Access keys", "iam", "list-access-keys", "--user-name", "$ID").reads(),
		cli("Attached policies", "iam", "list-attached-user-policies", "--user-name", "$ID").reads(),
		cli("Groups", "iam", "list-groups-for-user", "--user-name", "$ID").reads(),
		cli("Create access key", "iam", "create-access-key", "--user-name", "$ID"),
		cli("Deactivate access key", "iam", "update-access-key", "--user-name", "$ID", "--status", "Inactive", "--access-key-id").finish(),
		cli("Attach policy", "iam", "attach-user-policy", "--user-name", "$ID", "--policy-arn").finish(),
	},
	"AWS::Route53::HostedZone": {
		cli("List records", "route53", "list-resource-record-sets", "--hosted-zone-id", "$ID", "--output", "table").reads(),
		cli("Change records", "route53", "change-resource-record-sets", "--hosted-zone-id", "$ID", "--change-batch", "$INPUT").with(`{"Changes": [{"Action": "UPSERT", "ResourceRecordSet": {"Name": "", "Type": "A", "TTL": 300, "ResourceRecords": [{"Value": ""}]}}]}`),
	},
	"AWS::CloudFront::Distribution": {
		cli("Invalidate cache", "cloudfront", "create-invalidation", "--distribution-id", "$ID", "--paths", "/*"),
		cli("Invalidations", "cloudfront", "list-invalidations", "--distribution-id", "$ID").reads(),
	},
	"AWS::ApiGateway::RestApi": {
		cli("Routes", "apigateway", "get-resources", "--rest-api-id", "$ID").reads(),
		cli("Deploy to stage", "apigateway", "create-deployment", "--rest-api-id", "$ID", "--stage-name").finish(),
	},
	"AWS::Cognito::UserPool": {
		cli("List users", "cognito-idp", "list-users", "--user-pool-id", "$ID").reads(),
		cli("Create user", "cognito-idp", "admin-create-user", "--user-pool-id", "$ID", "--username").finish(),
		cli("Reset a password", "cognito-idp", "admin-reset-user-password", "--user-pool-id", "$ID", "--username").finish(),
		cli("Disable a user", "cognito-idp", "admin-disable-user", "--user-pool-id", "$ID", "--username").finish(),
	},
	"AWS::CloudWatch::Alarm": {
		cli("History", "cloudwatch", "describe-alarm-history", "--alarm-name", "$ID", "--max-items", "30").reads(),
		cli("Enable alarm actions", "cloudwatch", "enable-alarm-actions", "--alarm-names", "$ID"),
		cli("Disable alarm actions", "cloudwatch", "disable-alarm-actions", "--alarm-names", "$ID"),
		cli("Set state (test the alarm)", "cloudwatch", "set-alarm-state", "--alarm-name", "$ID", "--state-reason", "manual-test", "--state-value").finish(),
	},
	"AWS::Logs::LogGroup": {
		cli("Tail live", "logs", "tail", "$ID", "--follow").live(),
		cli("Search", "logs", "filter-log-events", "--log-group-name", "$ID", "--max-items", "200", "--filter-pattern").finish(),
		cli("Set retention (days)", "logs", "put-retention-policy", "--log-group-name", "$ID", "--retention-in-days").finish(),
	},
}

// actionsFor is the type's own verbs plus generic edit and delete.
func actionsFor(r row) []action {
	if r.acts != nil {
		return r.acts
	}
	if r.typ == "" {
		return nil
	}
	acts := slices.Clone(typeActions[r.typ])
	if r.typ == "AWS::Lambda::Function" {
		acts = append(acts, editCodeAction(r.id))
	}
	if a, ok := valueAction(r.typ, r.id); ok {
		acts = append(acts, a)
	}
	return append(acts, editAction(r.typ, r.id), deleteAction(r.typ, r.id))
}

// expand substitutes $ID and $INPUT. No shell is involved, so names from AWS stay inert.
func expand(args []string, id, input string) []string {
	name := id[strings.LastIndexAny(id, "/:")+1:]
	r := strings.NewReplacer("$ID", id, "$NAME", name, "$INPUT", input)
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = r.Replace(a)
	}
	return out
}

// quote makes s one literal shell word, for commands prefilled on the ":" line.
func quote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=,") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cliEnv points the aws CLI at the same profile and region as the screen.
func cliEnv(environ []string, profile, region, id string) []string {
	var out []string
	for _, e := range environ {
		k, _, _ := strings.Cut(e, "=")
		switch k {
		case "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN":
			if profile != "" { // env keys would silently beat the chosen profile
				continue
			}
		case "AWS_PROFILE", "AWS_DEFAULT_PROFILE":
			if profile != "" {
				continue
			}
		}
		out = append(out, e)
	}
	if profile != "" {
		out = append(out, "AWS_PROFILE="+profile)
	}
	return append(out, "AWS_REGION="+region, "AWS_DEFAULT_REGION="+region, "AWS_PAGER=", "ID="+id)
}

// isLive reports whether a ":" line needs the real terminal.
func isLive(line string) bool {
	f := strings.Fields(line)
	if len(f) > 0 && f[0] == "configure" && (len(f) == 1 || f[1] == "sso") {
		return true // asks questions
	}
	if len(f) < 2 {
		return false
	}
	switch f[0] + " " + f[1] {
	case "ssm start-session", "ecs execute-command", "sso login":
		return true
	case "logs tail":
		return slices.Contains(f, "--follow")
	}
	return false
}

// onTerminal runs a shell script on the real terminal, pausing on failure so
// the error can be read before the UI redraws.
func onTerminal(env []string, script string, args ...string) *exec.Cmd {
	script += ` || { echo; echo "Command failed. Press enter to return."; read -r _; }`
	cmd := exec.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = env
	return cmd
}

// runAWS runs one CLI command in the given profile and region.
func runAWS(ctx context.Context, profile, region string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "aws", args...)
	cmd.Env = cliEnv(os.Environ(), profile, region, "")
	return run(cmd)
}

func run(cmd *exec.Cmd) (string, error) {
	out, err := cmd.CombinedOutput()
	// ponytail: whole output in memory, last 1 MB shown; stream if that ever matters.
	text := string(out[max(0, len(out)-1<<20):])
	if err != nil {
		return "", fmt.Errorf("%s\n%w", strings.TrimSpace(text), err)
	}
	if strings.TrimSpace(text) == "" {
		text = "Done."
	}
	return text, nil
}

func decode(s string) (map[string]any, error) {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber() // keep large integers exact
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	if d.More() || m == nil {
		return nil, errors.New("not a single JSON object")
	}
	return m, nil
}

// patch is the JSON Patch turning original into edited, by top-level property.
func patch(original, edited string) (string, error) {
	a, err := decode(original)
	if err != nil {
		return "", err
	}
	b, err := decode(edited)
	if err != nil {
		return "", err
	}
	esc := strings.NewReplacer("~", "~0", "/", "~1")
	var ops []map[string]any
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if _, ok := b[k]; !ok {
			ops = append(ops, map[string]any{"op": "remove", "path": "/" + esc.Replace(k)})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if old, ok := a[k]; !ok || !reflect.DeepEqual(old, b[k]) {
			ops = append(ops, map[string]any{"op": "add", "path": "/" + esc.Replace(k), "value": b[k]})
		}
	}
	if len(ops) == 0 {
		return "", errors.New("no changes")
	}
	return pretty(ops)
}

func editAction(typ, id string) action {
	return action{
		name: "Edit",
		form: func(m *model) tea.Cmd { return m.resourceForm(typ, id) },
		template: func(ctx context.Context, cfg aws.Config) (string, error) {
			return getResource(ctx, cfg, typ, id)
		},
		preview: patch,
		sdk: func(ctx context.Context, cfg aws.Config, original, input string) (string, error) {
			doc, err := patch(original, input)
			if err != nil {
				return "", err
			}
			c := cloudcontrol.NewFromConfig(cfg)
			out, err := c.UpdateResource(ctx, &cloudcontrol.UpdateResourceInput{TypeName: &typ, Identifier: &id, PatchDocument: &doc})
			if err != nil {
				return "", err
			}
			return wait(ctx, c, out.ProgressEvent)
		},
	}
}

func deleteAction(typ, id string) action {
	return action{
		name: "Delete", danger: true,
		sdk: func(ctx context.Context, cfg aws.Config, _, _ string) (string, error) {
			c := cloudcontrol.NewFromConfig(cfg)
			out, err := c.DeleteResource(ctx, &cloudcontrol.DeleteResourceInput{TypeName: &typ, Identifier: &id})
			if err != nil {
				return "", err
			}
			return wait(ctx, c, out.ProgressEvent)
		},
	}
}

func createAction(typ string) action {
	return action{
		name: "Create",
		form: func(m *model) tea.Cmd { return m.resourceForm(typ, "") },
		template: func(ctx context.Context, cfg aws.Config) (string, error) {
			// Start from the type's required properties.
			out, err := cloudformation.NewFromConfig(cfg).DescribeType(ctx, &cloudformation.DescribeTypeInput{Type: cfntypes.RegistryTypeResource, TypeName: &typ})
			if err != nil {
				return "", err
			}
			var schema struct {
				Required []string `json:"required"`
			}
			if err := json.Unmarshal([]byte(aws.ToString(out.Schema)), &schema); err != nil {
				return "", err
			}
			props := map[string]any{}
			for _, k := range schema.Required {
				props[k] = ""
			}
			return pretty(props)
		},
		preview: func(_, input string) (string, error) {
			m, err := decode(input)
			if err != nil {
				return "", err
			}
			return pretty(m)
		},
		sdk: func(ctx context.Context, cfg aws.Config, _, input string) (string, error) {
			c := cloudcontrol.NewFromConfig(cfg)
			out, err := c.CreateResource(ctx, &cloudcontrol.CreateResourceInput{TypeName: &typ, DesiredState: &input})
			if err != nil {
				return "", err
			}
			return wait(ctx, c, out.ProgressEvent)
		},
	}
}

// wait polls a Cloud Control request until it finishes.
func wait(ctx context.Context, c *cloudcontrol.Client, e *cctypes.ProgressEvent) (string, error) {
	for {
		id := aws.ToString(e.Identifier)
		switch e.OperationStatus {
		case cctypes.OperationStatusSuccess:
			return fmt.Sprintf("Success: %s %s", e.Operation, id), nil
		case cctypes.OperationStatusFailed, cctypes.OperationStatusCancelComplete:
			return "", fmt.Errorf("%s %s %s: %s", e.Operation, id, e.OperationStatus, aws.ToString(e.StatusMessage))
		}
		token := e.RequestToken
		running := fmt.Sprintf("Still running in AWS. Check with:\n:cloudcontrol get-resource-request-status --request-token %s", aws.ToString(token))
		select {
		case <-ctx.Done():
			return running, nil
		case <-time.After(2 * time.Second):
		}
		out, err := c.GetResourceRequestStatus(ctx, &cloudcontrol.GetResourceRequestStatusInput{RequestToken: token})
		if err != nil {
			return "", fmt.Errorf("%w\n\n%s", err, running)
		}
		e = out.ProgressEvent
	}
}

// editorCommand opens text in the user's editor; read returns the result and cleans up.
func editorCommand(text string) (cmd *exec.Cmd, read func(error) (string, error), err error) {
	f, err := os.CreateTemp("", "atui-*.json") // created 0600
	if err != nil {
		return nil, nil, err
	}
	path := f.Name()
	_, werr := f.WriteString(text)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(path)
		return nil, nil, err
	}
	read = func(runErr error) (string, error) {
		defer os.Remove(path)
		if runErr != nil {
			return "", runErr
		}
		b, err := os.ReadFile(path)
		return string(bytes.TrimSpace(b)), err
	}
	return exec.Command("sh", "-c", `${VISUAL:-${EDITOR:-vi}} "$1"`, "sh", path), read, nil
}
