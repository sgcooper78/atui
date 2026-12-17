package main

// Lists with real columns, read through the AWS CLI. A service is one entry
// here: the command, where the items are in its output, and the columns.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
)

type view struct {
	name    string
	typ     string   // CloudFormation type: enables edit, delete and its actions
	cmd     string   // aws arguments; $ID is the parent row's id
	path    string   // JMESPath to the list of items
	id      string   // JMESPath of an item's identifier
	cols    []string // "Title=JMESPath"
	acts    []action
	drill   *view // what enter opens
	shortID bool  // the identifier is the last "/" segment of id
	newest  bool  // newest first (by the first column)
	linked  bool  // items are CloudFormation resources: open the real thing
}

const tagName = "Tags[?Key=='Name']|[0].Value"

var views = map[string]view{
	// Storage and data
	"AWS::S3::Bucket":      {name: "S3 buckets", typ: "AWS::S3::Bucket", cmd: "s3api list-buckets", path: "Buckets", id: "Name", cols: []string{"Bucket=Name", "Created=CreationDate"}},
	"AWS::DynamoDB::Table": {name: "DynamoDB tables", typ: "AWS::DynamoDB::Table", cmd: "dynamodb list-tables", path: "TableNames", id: "@", cols: []string{"Table=@"}},
	"AWS::RDS::DBInstance": {name: "RDS instances", typ: "AWS::RDS::DBInstance", cmd: "rds describe-db-instances", path: "DBInstances", id: "DBInstanceIdentifier",
		cols: []string{"Name=DBInstanceIdentifier", "State=DBInstanceStatus", "Engine=Engine", "Version=EngineVersion", "Class=DBInstanceClass", "Endpoint=Endpoint.Address"}},
	"AWS::RDS::DBCluster": {name: "Aurora / RDS clusters", typ: "AWS::RDS::DBCluster", cmd: "rds describe-db-clusters", path: "DBClusters", id: "DBClusterIdentifier",
		cols: []string{"Name=DBClusterIdentifier", "State=Status", "Engine=Engine", "Version=EngineVersion", "Endpoint=Endpoint"}},
	"AWS::Redshift::Cluster": {name: "Redshift", typ: "AWS::Redshift::Cluster", cmd: "redshift describe-clusters", path: "Clusters", id: "ClusterIdentifier",
		cols: []string{"Name=ClusterIdentifier", "State=ClusterStatus", "Node type=NodeType", "Nodes=NumberOfNodes"}},
	"elasticache": {name: "ElastiCache", cmd: "elasticache describe-cache-clusters", path: "CacheClusters", id: "CacheClusterId",
		cols: []string{"Cluster=CacheClusterId", "State=CacheClusterStatus", "Engine=Engine", "Version=EngineVersion", "Node type=CacheNodeType", "Nodes=NumCacheNodes"}},
	"opensearch": {name: "OpenSearch", cmd: "opensearch list-domain-names", path: "DomainNames", id: "DomainName", cols: []string{"Domain=DomainName", "Engine=EngineType"}},
	"AWS::EFS::FileSystem": {name: "EFS file systems", typ: "AWS::EFS::FileSystem", cmd: "efs describe-file-systems", path: "FileSystems", id: "FileSystemId",
		cols: []string{"Name=Name", "ID=FileSystemId", "State=LifeCycleState", "Mounts=NumberOfMountTargets"}},
	"backup": {name: "Backup vaults", cmd: "backup list-backup-vaults", path: "BackupVaultList", id: "BackupVaultName", cols: []string{"Vault=BackupVaultName", "Recovery points=NumberOfRecoveryPoints", "Created=CreationDate"},
		drill: &view{name: "Recovery points", cmd: "backup list-recovery-points-by-backup-vault --backup-vault-name $ID", path: "RecoveryPoints", id: "RecoveryPointArn", cols: []string{"Resource=ResourceArn", "State=Status", "Created=CreationDate"}}},
	"athena": {name: "Athena workgroups", cmd: "athena list-work-groups", path: "WorkGroups", id: "Name", cols: []string{"Workgroup=Name", "State=State"}},
	"glue": {name: "Glue jobs", cmd: "glue get-jobs", path: "Jobs", id: "Name", cols: []string{"Job=Name", "Glue=GlueVersion", "Modified=LastModifiedOn"},
		acts: []action{cli("Start run", "glue", "start-job-run", "--job-name", "$ID"), cli("Runs", "glue", "get-job-runs", "--job-name", "$ID", "--max-items", "20").reads()}},

	// Compute
	"AWS::EKS::Cluster": {name: "EKS clusters", typ: "AWS::EKS::Cluster", cmd: "eks list-clusters", path: "clusters", id: "@", cols: []string{"Cluster=@"},
		drill: &view{name: "Node groups", cmd: "eks list-nodegroups --cluster-name $ID", path: "nodegroups", id: "@", cols: []string{"Node group=@"}}},
	"AWS::ECR::Repository": {name: "ECR repositories", typ: "AWS::ECR::Repository", cmd: "ecr describe-repositories", path: "repositories", id: "repositoryName",
		cols:  []string{"Repository=repositoryName", "URI=repositoryUri", "Tags=imageTagMutability", "Created=createdAt"},
		drill: &view{name: "Images", cmd: "ecr describe-images --repository-name $ID", path: "imageDetails", id: "imageDigest", cols: []string{"Tag=imageTags[0]", "Size=imageSizeInBytes", "Pushed=imagePushedAt", "Digest=imageDigest"}}},
	"AWS::AutoScaling::AutoScalingGroup": {name: "Auto Scaling", typ: "AWS::AutoScaling::AutoScalingGroup", cmd: "autoscaling describe-auto-scaling-groups", path: "AutoScalingGroups", id: "AutoScalingGroupName",
		cols: []string{"Group=AutoScalingGroupName", "Min=MinSize", "Desired=DesiredCapacity", "Max=MaxSize", "Instances=length(Instances)"}},
	"AWS::EC2::Volume": {name: "EBS volumes", typ: "AWS::EC2::Volume", cmd: "ec2 describe-volumes", path: "Volumes", id: "VolumeId",
		cols: []string{"Name=" + tagName, "Volume=VolumeId", "State=State", "GiB=Size", "Type=VolumeType", "Attached to=Attachments[0].InstanceId", "AZ=AvailabilityZone"}},
	"snapshots": {name: "EBS snapshots", cmd: "ec2 describe-snapshots --owner-ids self", path: "Snapshots", id: "SnapshotId",
		cols: []string{"Snapshot=SnapshotId", "State=State", "GiB=VolumeSize", "Started=StartTime", "Description=Description"},
		acts: []action{cli("Delete snapshot", "ec2", "delete-snapshot", "--snapshot-id", "$ID").bad()}},
	"amis": {name: "AMIs (mine)", cmd: "ec2 describe-images --owners self", path: "Images", id: "ImageId",
		cols: []string{"Name=Name", "Image=ImageId", "State=State", "Created=CreationDate"},
		acts: []action{cli("Launch instance (type a type)", "ec2", "run-instances", "--image-id", "$ID", "--instance-type").finish(), cli("Deregister", "ec2", "deregister-image", "--image-id", "$ID").bad()}},
	"beanstalk": {name: "Elastic Beanstalk", cmd: "elasticbeanstalk describe-environments", path: "Environments", id: "EnvironmentName",
		cols: []string{"Environment=EnvironmentName", "State=Status", "Health=Health", "Application=ApplicationName"},
		acts: []action{cli("Restart app server", "elasticbeanstalk", "restart-app-server", "--environment-name", "$ID"), cli("Rebuild", "elasticbeanstalk", "rebuild-environment", "--environment-name", "$ID")}},
	"apprunner": {name: "App Runner", cmd: "apprunner list-services", path: "ServiceSummaryList", id: "ServiceArn", cols: []string{"Service=ServiceName", "State=Status", "URL=ServiceUrl"},
		acts: []action{cli("Deploy", "apprunner", "start-deployment", "--service-arn", "$ID"), cli("Pause", "apprunner", "pause-service", "--service-arn", "$ID"), cli("Resume", "apprunner", "resume-service", "--service-arn", "$ID")}},
	"batch": {name: "Batch job queues", cmd: "batch describe-job-queues", path: "jobQueues", id: "jobQueueName", cols: []string{"Queue=jobQueueName", "State=state", "Status=status", "Priority=priority"},
		drill: &view{name: "Running jobs", cmd: "batch list-jobs --job-queue $ID", path: "jobSummaryList", id: "jobId", cols: []string{"Job=jobName", "State=status", "ID=jobId"},
			acts: []action{cli("Terminate job", "batch", "terminate-job", "--reason", "from-atui", "--job-id", "$ID").bad()}}},

	// Networking
	"AWS::EC2::VPC": {name: "VPCs", typ: "AWS::EC2::VPC", cmd: "ec2 describe-vpcs", path: "Vpcs", id: "VpcId", cols: []string{"Name=" + tagName, "VPC=VpcId", "State=State", "CIDR=CidrBlock", "Default=IsDefault"}},
	"AWS::EC2::Subnet": {name: "Subnets", typ: "AWS::EC2::Subnet", cmd: "ec2 describe-subnets", path: "Subnets", id: "SubnetId",
		cols: []string{"Name=" + tagName, "Subnet=SubnetId", "VPC=VpcId", "CIDR=CidrBlock", "AZ=AvailabilityZone", "Free IPs=AvailableIpAddressCount"}},
	"AWS::EC2::SecurityGroup": {name: "Security groups", typ: "AWS::EC2::SecurityGroup", cmd: "ec2 describe-security-groups", path: "SecurityGroups", id: "GroupId",
		cols: []string{"Name=GroupName", "Group=GroupId", "VPC=VpcId", "Description=Description"}},
	"eips": {name: "Elastic IPs", cmd: "ec2 describe-addresses", path: "Addresses", id: "AllocationId", cols: []string{"Public IP=PublicIp", "Instance=InstanceId", "Private IP=PrivateIpAddress", "Allocation=AllocationId"},
		acts: []action{cli("Associate with instance", "ec2", "associate-address", "--allocation-id", "$ID", "--instance-id").finish(), cli("Release", "ec2", "release-address", "--allocation-id", "$ID").bad()}},
	"AWS::EC2::NatGateway": {name: "NAT gateways", typ: "AWS::EC2::NatGateway", cmd: "ec2 describe-nat-gateways", path: "NatGateways", id: "NatGatewayId", cols: []string{"Gateway=NatGatewayId", "State=State", "VPC=VpcId", "Subnet=SubnetId"}},
	"AWS::ElasticLoadBalancingV2::LoadBalancer": {name: "Load balancers", typ: "AWS::ElasticLoadBalancingV2::LoadBalancer", cmd: "elbv2 describe-load-balancers", path: "LoadBalancers", id: "LoadBalancerArn",
		cols: []string{"Name=LoadBalancerName", "State=State.Code", "Type=Type", "Scheme=Scheme", "DNS=DNSName"}},
	"AWS::ElasticLoadBalancingV2::TargetGroup": {name: "Target groups", typ: "AWS::ElasticLoadBalancingV2::TargetGroup", cmd: "elbv2 describe-target-groups", path: "TargetGroups", id: "TargetGroupArn",
		cols: []string{"Name=TargetGroupName", "Protocol=Protocol", "Port=Port", "Targets=TargetType"}},
	"AWS::Route53::HostedZone": {name: "Route 53 zones", typ: "AWS::Route53::HostedZone", cmd: "route53 list-hosted-zones", path: "HostedZones", id: "Id", shortID: true,
		cols:  []string{"Zone=Name", "Records=ResourceRecordSetCount", "Private=Config.PrivateZone"},
		drill: &view{name: "Records", cmd: "route53 list-resource-record-sets --hosted-zone-id $ID", path: "ResourceRecordSets", id: "Name", cols: []string{"Record=Name", "Type=Type", "TTL=TTL", "Value=ResourceRecords[0].Value", "Alias=AliasTarget.DNSName"}}},
	"AWS::CloudFront::Distribution": {name: "CloudFront", typ: "AWS::CloudFront::Distribution", cmd: "cloudfront list-distributions", path: "DistributionList.Items", id: "Id", cols: []string{"Domain=DomainName", "State=Status", "ID=Id", "Comment=Comment"}},
	"AWS::ApiGateway::RestApi":      {name: "API Gateway", typ: "AWS::ApiGateway::RestApi", cmd: "apigateway get-rest-apis", path: "items", id: "id", cols: []string{"API=name", "ID=id", "Created=createdDate", "Description=description"}},

	// Messaging and workflow
	"AWS::SQS::Queue": {name: "SQS queues", typ: "AWS::SQS::Queue", cmd: "sqs list-queues", path: "QueueUrls", id: "@", cols: []string{"Queue URL=@"}},
	"AWS::SNS::Topic": {name: "SNS topics", typ: "AWS::SNS::Topic", cmd: "sns list-topics", path: "Topics", id: "TopicArn", cols: []string{"Topic ARN=TopicArn"},
		drill: &view{name: "Subscriptions", cmd: "sns list-subscriptions-by-topic --topic-arn $ID", path: "Subscriptions", id: "SubscriptionArn", cols: []string{"Protocol=Protocol", "Endpoint=Endpoint"},
			acts: []action{cli("Unsubscribe", "sns", "unsubscribe", "--subscription-arn", "$ID").bad()}}},
	"AWS::StepFunctions::StateMachine": {name: "Step Functions", typ: "AWS::StepFunctions::StateMachine", cmd: "stepfunctions list-state-machines", path: "stateMachines", id: "stateMachineArn",
		cols: []string{"State machine=name", "Type=type", "Created=creationDate"},
		drill: &view{name: "Executions", cmd: "stepfunctions list-executions --state-machine-arn $ID --max-items 200", path: "executions", id: "executionArn", cols: []string{"Execution=name", "State=status", "Started=startDate", "Stopped=stopDate"},
			acts: []action{cli("History", "stepfunctions", "get-execution-history", "--execution-arn", "$ID", "--output", "table").reads(), cli("Stop execution", "stepfunctions", "stop-execution", "--execution-arn", "$ID")}}},
	"AWS::Events::Rule":                    {name: "EventBridge rules", typ: "AWS::Events::Rule", cmd: "events list-rules", path: "Rules", id: "Arn", cols: []string{"Rule=Name", "State=State", "Schedule=ScheduleExpression", "Description=Description"}},
	"AWS::Kinesis::Stream":                 {name: "Kinesis streams", typ: "AWS::Kinesis::Stream", cmd: "kinesis list-streams", path: "StreamNames", id: "@", cols: []string{"Stream=@"}},
	"AWS::KinesisFirehose::DeliveryStream": {name: "Firehose", typ: "AWS::KinesisFirehose::DeliveryStream", cmd: "firehose list-delivery-streams", path: "DeliveryStreamNames", id: "@", cols: []string{"Stream=@"}},

	// More compute, APIs, messaging and deploys
	"layers": {name: "Lambda layers", cmd: "lambda list-layers", path: "Layers", id: "LayerName",
		cols: []string{"Layer=LayerName", "Latest=LatestMatchingVersion.Version", "Runtimes=LatestMatchingVersion.CompatibleRuntimes"},
		acts: []action{cli("Versions", "lambda", "list-layer-versions", "--layer-name", "$ID").reads()}},
	"lightsail": {name: "Lightsail", cmd: "lightsail get-instances", path: "instances", id: "name",
		cols: []string{"Name=name", "State=state.name", "Blueprint=blueprintName", "Bundle=bundleId", "Public IP=publicIpAddress"},
		acts: []action{cli("Start", "lightsail", "start-instance", "--instance-name", "$ID"), cli("Stop", "lightsail", "stop-instance", "--instance-name", "$ID"), cli("Reboot", "lightsail", "reboot-instance", "--instance-name", "$ID"), cli("Delete instance", "lightsail", "delete-instance", "--instance-name", "$ID").bad()}},
	"AWS::ApiGatewayV2::Api": {name: "HTTP & WebSocket APIs", typ: "AWS::ApiGatewayV2::Api", cmd: "apigatewayv2 get-apis", path: "Items", id: "ApiId",
		cols: []string{"API=Name", "ID=ApiId", "Protocol=ProtocolType", "Endpoint=ApiEndpoint"}},
	"appsync": {name: "AppSync APIs", cmd: "appsync list-graphql-apis", path: "graphqlApis", id: "apiId", cols: []string{"API=name", "ID=apiId", "Auth=authenticationType"}},
	"AWS::SES::EmailIdentity": {name: "SES identities", typ: "AWS::SES::EmailIdentity", cmd: "sesv2 list-email-identities", path: "EmailIdentities", id: "IdentityName",
		cols: []string{"Identity=IdentityName", "Type=IdentityType", "Sending=SendingEnabled"}},
	"schedules": {name: "EventBridge schedules", cmd: "scheduler list-schedules", path: "Schedules", id: "Name", cols: []string{"Schedule=Name", "State=State", "Group=GroupName"}},
	"codedeploy": {name: "CodeDeploy", cmd: "deploy list-applications", path: "applications", id: "@", cols: []string{"Application=@"},
		drill: &view{name: "Deployment groups", cmd: "deploy list-deployment-groups --application-name $ID", path: "deploymentGroups", id: "@", cols: []string{"Group=@"}}},

	// Security
	"AWS::IAM::Role":              {name: "IAM roles", typ: "AWS::IAM::Role", cmd: "iam list-roles", path: "Roles", id: "RoleName", cols: []string{"Role=RoleName", "Created=CreateDate", "Description=Description"}},
	"AWS::IAM::User":              {name: "IAM users", typ: "AWS::IAM::User", cmd: "iam list-users", path: "Users", id: "UserName", cols: []string{"User=UserName", "Created=CreateDate", "Last sign-in=PasswordLastUsed"}},
	"AWS::SecretsManager::Secret": {name: "Secrets Manager", typ: "AWS::SecretsManager::Secret", cmd: "secretsmanager list-secrets", path: "SecretList", id: "ARN", cols: []string{"Secret=Name", "Changed=LastChangedDate", "Description=Description"}},
	"AWS::SSM::Parameter":         {name: "Parameter Store", typ: "AWS::SSM::Parameter", cmd: "ssm describe-parameters", path: "Parameters", id: "Name", cols: []string{"Parameter=Name", "Type=Type", "Modified=LastModifiedDate", "Version=Version"}},
	"AWS::Cognito::UserPool": {name: "Cognito pools", typ: "AWS::Cognito::UserPool", cmd: "cognito-idp list-user-pools --max-results 60", path: "UserPools", id: "Id", cols: []string{"Pool=Name", "ID=Id", "Created=CreationDate"},
		drill: &view{name: "Users", cmd: "cognito-idp list-users --user-pool-id $ID", path: "Users", id: "Username", cols: []string{"User=Username", "State=UserStatus", "Enabled=Enabled", "Created=UserCreateDate"}}},
	"certificates": {name: "Certificates (ACM)", cmd: "acm list-certificates", path: "CertificateSummaryList", id: "CertificateArn", cols: []string{"Domain=DomainName", "ARN=CertificateArn"},
		acts: []action{cli("Describe", "acm", "describe-certificate", "--certificate-arn", "$ID").reads(), cli("Delete certificate", "acm", "delete-certificate", "--certificate-arn", "$ID").bad()}},
	"accounts": {name: "Organization accounts", cmd: "organizations list-accounts", path: "Accounts", id: "Id", cols: []string{"Name=Name", "Account=Id", "State=Status", "Email=Email"}},

	// Monitoring and deploy
	"dashboards": {name: "CloudWatch dashboards", cmd: "cloudwatch list-dashboards", path: "DashboardEntries", id: "DashboardName", cols: []string{"Dashboard=DashboardName", "Modified=LastModified"},
		acts: []action{cli("Show definition", "cloudwatch", "get-dashboard", "--dashboard-name", "$ID").reads()}},
	"trails": {name: "CloudTrail trails", cmd: "cloudtrail describe-trails", path: "trailList", id: "Name", cols: []string{"Trail=Name", "Home=HomeRegion", "Bucket=S3BucketName", "All regions=IsMultiRegionTrail"},
		acts: []action{cli("Recent events", "cloudtrail", "lookup-events", "--max-items", "30").reads(), cli("Status", "cloudtrail", "get-trail-status", "--name", "$ID").reads()}},
	"AWS::CloudFormation::Stack": {name: "CloudFormation", typ: "AWS::CloudFormation::Stack", cmd: "cloudformation describe-stacks", path: "Stacks", id: "StackId",
		cols:  []string{"Stack=StackName", "State=StackStatus", "Created=CreationTime", "Updated=LastUpdatedTime"},
		drill: &view{name: "Resources", cmd: "cloudformation list-stack-resources --stack-name $ID", linked: true, path: "StackResourceSummaries", id: "LogicalResourceId", cols: []string{"Logical ID=LogicalResourceId", "State=ResourceStatus", "Type=ResourceType", "Physical ID=PhysicalResourceId"}}},
	"AWS::CodePipeline::Pipeline": {name: "CodePipeline", typ: "AWS::CodePipeline::Pipeline", cmd: "codepipeline list-pipelines", path: "pipelines", id: "name", cols: []string{"Pipeline=name", "Version=version", "Updated=updated"}},
	"AWS::CodeBuild::Project": {name: "CodeBuild", typ: "AWS::CodeBuild::Project", cmd: "codebuild list-projects", path: "projects", id: "@", cols: []string{"Project=@"},
		drill: &view{name: "Builds", cmd: "codebuild list-builds-for-project --project-name $ID", path: "ids", id: "@", cols: []string{"Build=@"},
			acts: []action{cli("Details", "codebuild", "batch-get-builds", "--ids", "$ID").reads(), cli("Retry", "codebuild", "retry-build", "--id", "$ID"), cli("Stop", "codebuild", "stop-build", "--id", "$ID")}}},
	"amplify": {name: "Amplify apps", cmd: "amplify list-apps", path: "apps", id: "appId", cols: []string{"App=name", "ID=appId", "Domain=defaultDomain"}},
}

// query selects, per item, [id, column..., whole item].
func (v view) query() string {
	fields := []string{v.id}
	for _, c := range v.cols {
		_, expr, _ := strings.Cut(c, "=")
		fields = append(fields, expr)
	}
	return v.path + "[].[" + strings.Join(append(fields, "@"), ",") + "]"
}

// profileKey carries the chosen profile to list functions.
type profileKey struct{}

// awsJSON runs a read-only CLI command and decodes what it prints.
func awsJSON(ctx context.Context, cfg aws.Config, out any, args ...string) error {
	profile, _ := ctx.Value(profileKey{}).(string)
	cmd := exec.CommandContext(ctx, "aws", append(args, "--output", "json")...)
	cmd.Env = cliEnv(os.Environ(), profile, cfg.Region, "")
	b, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

func cell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		if len(x) > 16 && x[4] == '-' && x[10] == 'T' { // timestamps to the minute
			return x[:10] + " " + x[11:16]
		}
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func size(n float64) string {
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if n < 1024 {
			return strings.TrimSuffix(fmt.Sprintf("%.1f", n), ".0") + " " + u
		}
		n /= 1024
	}
	return fmt.Sprintf("%.1f TB", n)
}

// rows turns the query result into table rows.
func (v view) rows(items [][]any) table {
	t := table{}
	for _, c := range v.cols {
		title, _, _ := strings.Cut(c, "=")
		t.cols = append(t.cols, title)
	}
	for _, item := range items {
		if len(item) != len(v.cols)+2 {
			continue
		}
		id := cell(item[0])
		if s, ok := item[0].(string); ok {
			id = s // never reformat an identifier
		}
		if v.shortID {
			id = id[strings.LastIndex(id, "/")+1:]
		}
		r := row{id: id, typ: v.typ, detail: static(item[len(item)-1])}
		for i, val := range item[1 : len(item)-1] {
			text := cell(val)
			if n, ok := val.(float64); ok && t.cols[i] == "Size" {
				text = size(n)
			}
			r.cells = append(r.cells, text)
		}
		r.acts = v.acts
		r.metrics = metricsFor(cmp.Or(v.typ, v.name), id, r.cells[0])
		if v.typ == "AWS::CodeBuild::Project" {
			r.logs = "/aws/codebuild/" + id
		}
		if d := v.drill; d != nil {
			sub := *d
			r.child = &service{id: "child:" + sub.name + ":" + id, name: sub.name + " · " + r.cells[0], list: sub.list(id)}
		}
		if res, ok := item[len(item)-1].(map[string]any); ok && v.linked {
			typ, _ := res["ResourceType"].(string)
			if phys, _ := res["PhysicalResourceId"].(string); phys != "" && strings.HasPrefix(typ, "AWS::") {
				cells := r.cells
				r = linkRow(typ, phys)
				r.cells = cells
			}
		}
		t.rows = append(t.rows, r)
	}
	sortRows(t.rows)
	if v.newest {
		slices.Reverse(t.rows)
	}
	return t
}

func (v view) list(parent string) func(context.Context, aws.Config) (table, error) {
	return func(ctx context.Context, cfg aws.Config) (table, error) {
		args := expand(strings.Fields(v.cmd), parent, "")
		var items [][]any
		if err := awsJSON(ctx, cfg, &items, append(args, "--query", v.query())...); err != nil {
			return v.rows(nil), err
		}
		return v.rows(items), nil
	}
}

// ---- S3: browse folders and objects ----

func objectActions(bucket string) []action {
	url := "s3://" + bucket + "/$ID"
	return []action{
		cli("View contents", "s3", "cp", url, "-").reads(),
		cli("Download", "s3", "cp", url, ".").finish(),
		cli("Temporary download link", "s3", "presign", url),
		cli("Info", "s3api", "head-object", "--bucket", bucket, "--key", "$ID").reads(),
		cli("Delete object", "s3", "rm", url).bad(),
	}
}

func listObjects(bucket, prefix string) func(context.Context, aws.Config) (table, error) {
	return func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Key", "Size", "Modified"}}
		var out struct {
			CommonPrefixes []struct{ Prefix string }
			Contents       []struct {
				Key          string
				Size         float64
				LastModified string
			}
		}
		// ponytail: first 2000 entries of a folder; add paging if that bites.
		err := awsJSON(ctx, cfg, &out, "s3api", "list-objects-v2", "--bucket", bucket, "--prefix", prefix, "--delimiter", "/", "--max-items", "2000")
		if err != nil {
			return t, err
		}
		for _, d := range out.CommonPrefixes {
			name := strings.TrimPrefix(d.Prefix, prefix)
			t.rows = append(t.rows, row{id: d.Prefix, cells: []string{"▸ " + name, "", ""},
				child: &service{id: "child:s3:" + bucket + "/" + d.Prefix, name: bucket + "/" + d.Prefix, list: listObjects(bucket, d.Prefix)}})
		}
		for _, o := range out.Contents {
			t.rows = append(t.rows, row{id: o.Key, cells: []string{cmp.Or(strings.TrimPrefix(o.Key, prefix), o.Key), size(o.Size), cell(o.LastModified)},
				acts: append([]action{editObject(bucket, o.Key)}, objectActions(bucket)...), detail: static(o)})
		}
		return t, nil
	}
}

// ---- ECS: clusters and services need a list call and then a describe ----

func describeECS(ctx context.Context, cfg aws.Config, list []string, key string, describe []string, flag string, batch int) ([]map[string]any, error) {
	var arns []string
	if err := awsJSON(ctx, cfg, &arns, append(list, "--query", key)...); err != nil {
		return nil, err
	}
	var all []map[string]any
	for i := 0; i < len(arns); i += batch {
		var part []map[string]any
		args := append(append([]string{}, describe...), flag)
		if err := awsJSON(ctx, cfg, &part, append(args, arns[i:min(i+batch, len(arns))]...)...); err != nil {
			return nil, err
		}
		all = append(all, part...)
	}
	return all, nil
}

func listECSClusters(ctx context.Context, cfg aws.Config) (table, error) {
	t := table{cols: []string{"Cluster", "State", "Services", "Running", "Pending"}}
	items, err := describeECS(ctx, cfg, []string{"ecs", "list-clusters"}, "clusterArns",
		[]string{"ecs", "describe-clusters", "--query", "clusters"}, "--clusters", 100)
	for _, c := range items {
		name := cell(c["clusterName"])
		t.rows = append(t.rows, row{id: name, typ: "AWS::ECS::Cluster", detail: static(c), metrics: metricsFor("AWS::ECS::Cluster", name, name),
			cells: []string{name, cell(c["status"]), cell(c["activeServicesCount"]), cell(c["runningTasksCount"]), cell(c["pendingTasksCount"])},
			child: &service{id: "child:ecs:" + name, name: "Services · " + name, list: listECSServices(name)}})
	}
	sortRows(t.rows)
	return t, err
}

func listECSServices(cluster string) func(context.Context, aws.Config) (table, error) {
	return func(ctx context.Context, cfg aws.Config) (table, error) {
		t := table{cols: []string{"Service", "State", "Desired", "Running", "Pending", "Launch"}}
		items, err := describeECS(ctx, cfg, []string{"ecs", "list-services", "--cluster", cluster}, "serviceArns",
			[]string{"ecs", "describe-services", "--cluster", cluster, "--query", "services"}, "--services", 10)
		base := []string{"ecs", "update-service", "--cluster", cluster, "--service", "$ID"}
		acts := []action{
			cli("Redeploy", append(base, "--force-new-deployment")...),
			cli("Scale (desired count)", append(base, "--desired-count")...).finish(),
			cli("Stop (scale to 0)", append(base, "--desired-count", "0")...),
			cli("Tasks", "ecs", "list-tasks", "--cluster", cluster, "--service-name", "$ID").reads(),
			cli("Delete service", "ecs", "delete-service", "--cluster", cluster, "--service", "$ID", "--force").bad(),
		}
		for _, s := range items {
			name := cell(s["serviceName"])
			t.rows = append(t.rows, row{id: name, acts: acts, detail: static(s),
				metrics: metricsOf("AWS/ECS", "ClusterName", cluster[strings.LastIndex(cluster, "/")+1:], "CPUUtilization:Average:ServiceName="+name, "MemoryUtilization:Average:ServiceName="+name),
				cells:   []string{name, cell(s["status"]), cell(s["desiredCount"]), cell(s["runningCount"]), cell(s["pendingCount"]), cell(s["launchType"])}})
		}
		sortRows(t.rows)
		return t, err
	}
}
