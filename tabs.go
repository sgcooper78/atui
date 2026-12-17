package main

// A resource opens as a row of tabs. Each tab is an ordinary screen, made the
// first time it is shown and kept, so switching back and forth is instant.

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	tea "github.com/charmbracelet/bubbletea"
)

type tabset struct {
	names   []string
	open    []keyFunc // pushes the tab's screen
	screens []*screen
	cur     int
}

func (t *tabset) add(name string, open keyFunc) {
	t.names, t.open, t.screens = append(t.names, name), append(t.open, open), append(t.screens, nil)
}

// switchTab swaps the screen on top for another tab of the same resource.
func (m *model) switchTab(i int) tea.Cmd {
	t := m.top().tabs
	i = (i + len(t.names)) % len(t.names)
	if i == t.cur {
		return nil
	}
	m.filtering = false
	m.stack = m.stack[:len(m.stack)-1]
	t.cur = i
	if s := t.screens[i]; s != nil {
		m.stack = append(m.stack, s)
		m.rebuild()
		if s.stale || s.windowed && s.window != m.window {
			s.stale = false
			return m.fetch(s)
		}
		return nil
	}
	cmd := t.open[i](m)
	t.screens[i], m.top().tabs = m.top(), t
	return cmd
}

// tabNamed is the index of a tab on the current screen, or -1.
func (m *model) tabNamed(name string) int {
	if t := m.top().tabs; t != nil {
		return slices.Index(t.names, name)
	}
	return -1
}

func (m *model) openResource(r row) tea.Cmd {
	panels, extra, replaced := workPanels(r)
	t := &tabset{}
	t.add("Overview", func(m *model) tea.Cmd { return m.overview(r, extra, replaced) })
	for _, p := range panels {
		t.add(p.id, p.open)
	}
	if r.child != nil {
		name, _, _ := strings.Cut(r.child.name, " · ")
		if strings.HasPrefix(r.child.id, "child:s3:") {
			name = "Files"
		}
		t.add(name, func(m *model) tea.Cmd { return m.pushList(*r.child) })
	}
	for _, v := range relatedTabs[r.typ] {
		s := relatedService(r.typ, v, r.id)
		t.add(v.name, func(m *model) tea.Cmd { return m.pushList(s) })
	}
	if strings.HasPrefix(r.typ, "AWS::") {
		s := relatedService(r.typ, historyView, r.id)
		t.add("History", func(m *model) tea.Cmd { return m.pushList(s) })
	}
	if r.metrics != nil {
		t.add("Metrics", func(m *model) tea.Cmd { return m.metricsScreen(r) })
	}
	if r.logs != "" {
		t.add("Logs", func(m *model) tea.Cmd { return m.logsScreen(r) })
		t.add("Insights", func(m *model) tea.Cmd {
			item := row{id: r.logs, typ: "Logs Insights"}
			return m.testPanel("Insights "+r.logs, item, insights(r.logs, func() time.Duration { return windows[m.window] }), insightSamples)
		})
	}
	cmd := t.open[0](m)
	t.screens[0], m.top().tabs = m.top(), t
	return cmd
}

func relatedService(typ string, v view, parent string) service {
	// The ID carries enough to rebuild the list from a pin.
	return service{"child:rel#" + typ + "#" + v.name + "#" + parent, v.name + " · " + parent[strings.LastIndexAny(parent, "/:")+1:], v.list(parent)}
}

// relatedTabs are the lists that belong to one resource. $ID is that resource.
var relatedTabs = map[string][]view{
	"AWS::Lambda::Function": {
		{name: "Triggers", cmd: "lambda list-event-source-mappings --function-name $ID", path: "EventSourceMappings", id: "UUID",
			cols: []string{"Source=EventSourceArn", "State=State", "Batch=BatchSize", "Last result=LastProcessingResult"},
			acts: []action{cli("Enable", "lambda", "update-event-source-mapping", "--uuid", "$ID", "--enabled"), cli("Disable", "lambda", "update-event-source-mapping", "--uuid", "$ID", "--no-enabled"), cli("Delete trigger", "lambda", "delete-event-source-mapping", "--uuid", "$ID").bad()}},
		{name: "Versions", cmd: "lambda list-versions-by-function --function-name $ID", path: "Versions", id: "Version",
			cols: []string{"Version=Version", "Modified=LastModified", "Runtime=Runtime", "Description=Description"}},
		{name: "Aliases", cmd: "lambda list-aliases --function-name $ID", path: "Aliases", id: "Name", cols: []string{"Alias=Name", "Version=FunctionVersion", "Description=Description"}},
	},
	"AWS::EC2::Instance": {
		{name: "Volumes", typ: "AWS::EC2::Volume", cmd: "ec2 describe-volumes --filters Name=attachment.instance-id,Values=$ID", path: "Volumes", id: "VolumeId",
			cols: []string{"Volume=VolumeId", "State=State", "GiB=Size", "Type=VolumeType", "Device=Attachments[0].Device"}},
		{name: "Security groups", typ: "AWS::EC2::SecurityGroup", cmd: "ec2 describe-instances --instance-ids $ID", path: "Reservations[0].Instances[0].SecurityGroups", id: "GroupId",
			cols: []string{"Group=GroupName", "ID=GroupId"}},
		{name: "Network", cmd: "ec2 describe-network-interfaces --filters Name=attachment.instance-id,Values=$ID", path: "NetworkInterfaces", id: "NetworkInterfaceId",
			cols: []string{"Interface=NetworkInterfaceId", "State=Status", "Private IP=PrivateIpAddress", "Public IP=Association.PublicIp", "Subnet=SubnetId"}},
	},
	"AWS::EC2::SecurityGroup": {
		{name: "Rules", cmd: "ec2 describe-security-group-rules --filters Name=group-id,Values=$ID", path: "SecurityGroupRules", id: "SecurityGroupRuleId",
			cols: []string{"Rule=SecurityGroupRuleId", "Outbound=IsEgress", "Protocol=IpProtocol", "From=FromPort", "To=ToPort", "CIDR=CidrIpv4", "Group=ReferencedGroupInfo.GroupId"}},
	},
	"AWS::RDS::DBInstance": {
		{name: "Events", newest: true, cmd: "rds describe-events --source-type db-instance --source-identifier $ID --duration 10080", path: "Events", id: "Date", cols: []string{"When=Date", "Message=Message"}},
		{name: "Snapshots", cmd: "rds describe-db-snapshots --db-instance-identifier $ID", path: "DBSnapshots", id: "DBSnapshotIdentifier",
			cols: []string{"Snapshot=DBSnapshotIdentifier", "State=Status", "Created=SnapshotCreateTime"},
			acts: []action{cli("Delete snapshot", "rds", "delete-db-snapshot", "--db-snapshot-identifier", "$ID").bad()}},
	},
	"AWS::RDS::DBCluster": {
		{name: "Snapshots", cmd: "rds describe-db-cluster-snapshots --db-cluster-identifier $ID", path: "DBClusterSnapshots", id: "DBClusterSnapshotIdentifier",
			cols: []string{"Snapshot=DBClusterSnapshotIdentifier", "State=Status", "Created=SnapshotCreateTime"}},
	},
	"AWS::CloudFormation::Stack": {
		{name: "Events", newest: true, cmd: "cloudformation describe-stack-events --stack-name $ID --max-items 100", path: "StackEvents", id: "EventId",
			cols: []string{"When=Timestamp", "State=ResourceStatus", "Resource=LogicalResourceId", "Reason=ResourceStatusReason"}},
		{name: "Outputs", cmd: "cloudformation describe-stacks --stack-name $ID", path: "Stacks[0].Outputs", id: "OutputKey", cols: []string{"Output=OutputKey", "Value=OutputValue"}},
	},
	"AWS::AutoScaling::AutoScalingGroup": {
		{name: "Instances", cmd: "autoscaling describe-auto-scaling-groups --auto-scaling-group-names $ID", path: "AutoScalingGroups[0].Instances", id: "InstanceId",
			cols: []string{"Instance=InstanceId", "State=LifecycleState", "Health=HealthStatus", "AZ=AvailabilityZone"}},
		{name: "Activity", newest: true, cmd: "autoscaling describe-scaling-activities --auto-scaling-group-name $ID --max-items 50", path: "Activities", id: "ActivityId",
			cols: []string{"When=StartTime", "State=StatusCode", "What=Description"}},
	},
	"AWS::ElasticLoadBalancingV2::LoadBalancer": {
		{name: "Listeners", cmd: "elbv2 describe-listeners --load-balancer-arn $ID", path: "Listeners", id: "ListenerArn", cols: []string{"Port=Port", "Protocol=Protocol", "ARN=ListenerArn"}},
	},
	"AWS::ElasticLoadBalancingV2::TargetGroup": {
		{name: "Targets", cmd: "elbv2 describe-target-health --target-group-arn $ID", path: "TargetHealthDescriptions", id: "Target.Id",
			cols: []string{"Target=Target.Id", "Port=Target.Port", "State=TargetHealth.State", "Reason=TargetHealth.Reason"}},
	},
	"AWS::IAM::Role": {
		{name: "Policies", cmd: "iam list-attached-role-policies --role-name $ID", path: "AttachedPolicies", id: "PolicyArn", cols: []string{"Policy=PolicyName", "ARN=PolicyArn"}},
	},
	"AWS::IAM::User": {
		{name: "Policies", cmd: "iam list-attached-user-policies --user-name $ID", path: "AttachedPolicies", id: "PolicyArn", cols: []string{"Policy=PolicyName", "ARN=PolicyArn"}},
		{name: "Access keys", cmd: "iam list-access-keys --user-name $ID", path: "AccessKeyMetadata", id: "AccessKeyId", cols: []string{"Key=AccessKeyId", "State=Status", "Created=CreateDate"}},
		{name: "Groups", cmd: "iam list-groups-for-user --user-name $ID", path: "Groups", id: "GroupName", cols: []string{"Group=GroupName", "Created=CreateDate"}},
	},
	"AWS::CodePipeline::Pipeline": {
		{name: "Stages", cmd: "codepipeline get-pipeline-state --name $ID", path: "stageStates", id: "stageName", cols: []string{"Stage=stageName", "State=latestExecution.status"}},
		{name: "Runs", newest: true, cmd: "codepipeline list-pipeline-executions --pipeline-name $ID --max-items 30", path: "pipelineExecutionSummaries", id: "pipelineExecutionId",
			cols: []string{"Started=startTime", "State=status", "Run=pipelineExecutionId"}},
	},
	"AWS::CloudWatch::Alarm": {
		{name: "History", newest: true, cmd: "cloudwatch describe-alarm-history --alarm-name $ID --max-items 50", path: "AlarmHistoryItems", id: "Timestamp",
			cols: []string{"When=Timestamp", "Type=HistoryItemType", "Summary=HistorySummary"}},
	},
	"AWS::CloudFront::Distribution": {
		{name: "Invalidations", newest: true, cmd: "cloudfront list-invalidations --distribution-id $ID", path: "InvalidationList.Items", id: "Id", cols: []string{"Created=CreateTime", "State=Status", "ID=Id"}},
	},
	"AWS::Events::Rule": {
		{name: "Targets", cmd: "events list-targets-by-rule --rule $NAME", path: "Targets", id: "Id", cols: []string{"ID=Id", "Target=Arn"}},
	},
	"AWS::ECS::Cluster": {
		{name: "Tasks", cmd: "ecs list-tasks --cluster $ID", path: "taskArns", id: "@", cols: []string{"Task=@"},
			acts: []action{cli("Stop task", "ecs", "stop-task", "--task", "$ID", "--cluster").finish()}},
	},
}

var instanceCols = []string{"Name=Tags[?Key=='Name']|[0].Value", "Instance=InstanceId", "State=State.Name", "Type=InstanceType", "Private IP=PrivateIpAddress"}

var routeCols = []string{"Route table=RouteTableId", "Routes=length(Routes)", "First target=Routes[?GatewayId!='local']|[0].GatewayId"}

func init() {
	in := func(filter string) view {
		return view{name: "Instances", typ: "AWS::EC2::Instance", cmd: "ec2 describe-instances --filters Name=" + filter + ",Values=$ID", path: "Reservations[].Instances[]", id: "InstanceId", cols: instanceCols}
	}
	routes := func(filter string) view {
		return view{name: "Route tables", cmd: "ec2 describe-route-tables --filters Name=" + filter + ",Values=$ID", path: "RouteTables", id: "RouteTableId", cols: routeCols}
	}
	relatedTabs["AWS::EC2::VPC"] = []view{
		{name: "Subnets", typ: "AWS::EC2::Subnet", cmd: "ec2 describe-subnets --filters Name=vpc-id,Values=$ID", path: "Subnets", id: "SubnetId",
			cols: []string{"Subnet=SubnetId", "CIDR=CidrBlock", "AZ=AvailabilityZone", "Free IPs=AvailableIpAddressCount"}},
		{name: "Security groups", typ: "AWS::EC2::SecurityGroup", cmd: "ec2 describe-security-groups --filters Name=vpc-id,Values=$ID", path: "SecurityGroups", id: "GroupId",
			cols: []string{"Group=GroupName", "ID=GroupId", "Description=Description"}},
		routes("vpc-id"),
		in("vpc-id"),
	}
	relatedTabs["AWS::EC2::Subnet"] = []view{in("subnet-id"), routes("association.subnet-id")}
}

// ---- metrics ----

type metricDef struct {
	namespace, dimension string
	names                []string // "Name", "Name:Stat" or "Name:Stat:OtherDimension=value"
}

// Keyed by CloudFormation type, or by the list's name when it has no type.
var typeMetrics = map[string]metricDef{
	"AWS::RDS::DBInstance":                      {"AWS/RDS", "DBInstanceIdentifier", []string{"CPUUtilization", "DatabaseConnections", "FreeStorageSpace", "FreeableMemory", "ReadLatency", "WriteLatency"}},
	"AWS::RDS::DBCluster":                       {"AWS/RDS", "DBClusterIdentifier", []string{"CPUUtilization", "DatabaseConnections", "FreeableMemory", "VolumeBytesUsed"}},
	"AWS::Redshift::Cluster":                    {"AWS/Redshift", "ClusterIdentifier", []string{"CPUUtilization", "DatabaseConnections", "PercentageDiskSpaceUsed"}},
	"AWS::DynamoDB::Table":                      {"AWS/DynamoDB", "TableName", []string{"ConsumedReadCapacityUnits:Sum", "ConsumedWriteCapacityUnits:Sum", "ReadThrottleEvents:Sum", "WriteThrottleEvents:Sum"}},
	"ElastiCache":                               {"AWS/ElastiCache", "CacheClusterId", []string{"CPUUtilization", "CurrConnections", "CacheHits:Sum", "CacheMisses:Sum", "Evictions:Sum"}},
	"AWS::EFS::FileSystem":                      {"AWS/EFS", "FileSystemId", []string{"ClientConnections:Sum", "TotalIOBytes:Sum", "PercentIOLimit"}},
	"AWS::S3::Bucket":                           {"AWS/S3", "BucketName", []string{"BucketSizeBytes:Average:StorageType=StandardStorage", "NumberOfObjects:Average:StorageType=AllStorageTypes"}},
	"AWS::ECS::Cluster":                         {"AWS/ECS", "ClusterName", []string{"CPUUtilization", "MemoryUtilization"}},
	"AWS::EKS::Cluster":                         {"ContainerInsights", "ClusterName", []string{"node_cpu_utilization", "node_memory_utilization", "cluster_failed_node_count:Maximum"}},
	"AWS::AutoScaling::AutoScalingGroup":        {"AWS/EC2", "AutoScalingGroupName", []string{"CPUUtilization", "NetworkIn:Sum", "NetworkOut:Sum"}},
	"AWS::EC2::Volume":                          {"AWS/EBS", "VolumeId", []string{"VolumeReadOps:Sum", "VolumeWriteOps:Sum", "VolumeQueueLength", "BurstBalance"}},
	"AWS::EC2::NatGateway":                      {"AWS/NATGateway", "NatGatewayId", []string{"BytesOutToDestination:Sum", "ActiveConnectionCount:Maximum", "ErrorPortAllocation:Sum"}},
	"AWS::ElasticLoadBalancingV2::LoadBalancer": {"AWS/ApplicationELB", "LoadBalancer", []string{"RequestCount:Sum", "TargetResponseTime", "HTTPCode_Target_5XX_Count:Sum", "HTTPCode_ELB_5XX_Count:Sum"}},
	"AWS::ElasticLoadBalancingV2::TargetGroup":  {"AWS/ApplicationELB", "TargetGroup", []string{"RequestCountPerTarget:Sum"}},
	"AWS::ApiGateway::RestApi":                  {"AWS/ApiGateway", "ApiName", []string{"Count:Sum", "4XXError:Sum", "5XXError:Sum", "Latency"}},
	"AWS::ApiGatewayV2::Api":                    {"AWS/ApiGateway", "ApiId", []string{"Count:Sum", "4xx:Sum", "5xx:Sum", "Latency"}},
	"AWS::CloudFront::Distribution":             {"AWS/CloudFront", "DistributionId", []string{"Requests:Sum:Region=Global", "BytesDownloaded:Sum:Region=Global", "4xxErrorRate:Average:Region=Global", "5xxErrorRate:Average:Region=Global"}},
	"AppSync APIs":                              {"AWS/AppSync", "GraphQLAPIId", []string{"4XXError:Sum", "5XXError:Sum", "Latency"}},
	"Amplify apps":                              {"AWS/AmplifyHosting", "App", []string{"Requests:Sum", "4xxErrors:Sum", "5xxErrors:Sum", "Latency"}},
	"AWS::SQS::Queue":                           {"AWS/SQS", "QueueName", []string{"ApproximateNumberOfMessagesVisible:Maximum", "NumberOfMessagesSent:Sum", "NumberOfMessagesReceived:Sum", "ApproximateAgeOfOldestMessage:Maximum"}},
	"AWS::SNS::Topic":                           {"AWS/SNS", "TopicName", []string{"NumberOfMessagesPublished:Sum", "NumberOfNotificationsDelivered:Sum", "NumberOfNotificationsFailed:Sum"}},
	"AWS::StepFunctions::StateMachine":          {"AWS/States", "StateMachineArn", []string{"ExecutionsStarted:Sum", "ExecutionsSucceeded:Sum", "ExecutionsFailed:Sum", "ExecutionTime"}},
	"AWS::Events::Rule":                         {"AWS/Events", "RuleName", []string{"TriggeredRules:Sum", "Invocations:Sum", "FailedInvocations:Sum"}},
	"AWS::Kinesis::Stream":                      {"AWS/Kinesis", "StreamName", []string{"IncomingRecords:Sum", "IncomingBytes:Sum", "GetRecords.IteratorAgeMilliseconds:Maximum"}},
	"AWS::KinesisFirehose::DeliveryStream":      {"AWS/Firehose", "DeliveryStreamName", []string{"IncomingRecords:Sum", "IncomingBytes:Sum", "DeliveryToS3.Success"}},
	"AWS::CodeBuild::Project":                   {"AWS/CodeBuild", "ProjectName", []string{"Builds:Sum", "FailedBuilds:Sum", "Duration"}},
	"OpenSearch":                                {"AWS/ES", "DomainName", []string{"CPUUtilization:Average:ClientId=$ACCOUNT", "JVMMemoryPressure:Maximum:ClientId=$ACCOUNT", "FreeStorageSpace:Minimum:ClientId=$ACCOUNT", "SearchRate:Average:ClientId=$ACCOUNT"}},
	"AWS::EC2::Instance":                        {"AWS/EC2", "InstanceId", []string{"CPUUtilization", "NetworkIn:Sum", "NetworkOut:Sum", "StatusCheckFailed:Maximum"}},
	"AWS::Logs::LogGroup":                       {"AWS/Logs", "LogGroupName", []string{"IncomingLogEvents:Sum", "IncomingBytes:Sum"}},
}

// metricsFor is the CloudWatch graphs a resource of this kind has, or nil. name
// is its first column, for the services that report by name rather than ID.
func metricsFor(kind, id, name string) *metricSpec {
	d, ok := typeMetrics[kind]
	if !ok {
		return nil
	}
	// Usually the dimension is the last segment of a URL or ARN identifier.
	value := id[strings.LastIndexAny(id, "/:")+1:]
	switch kind {
	case "AWS::StepFunctions::StateMachine", "AWS::Logs::LogGroup":
		value = id
	case "AWS::ApiGateway::RestApi":
		value = name
	case "AWS::ElasticLoadBalancingV2::LoadBalancer":
		if _, after, ok := strings.Cut(id, ":loadbalancer/"); ok {
			value = after
		}
		if strings.HasPrefix(value, "net/") {
			d.namespace, d.names = "AWS/NetworkELB", []string{"ActiveFlowCount", "NewFlowCount:Sum", "ProcessedBytes:Sum"}
		}
	case "AWS::ElasticLoadBalancingV2::TargetGroup":
		value = id[strings.LastIndex(id, ":")+1:]
	}
	return metricsOf(d.namespace, d.dimension, value, d.names...)
}

// ---- tab screens ----

func (m *model) metricsScreen(r row) tea.Cmd {
	return m.push(&screen{title: "Metrics " + r.id, kind: "text", item: &r, windowed: true,
		load: func(ctx context.Context, cfg aws.Config, w time.Duration) (result, error) {
			text, charts, err := fetchMetrics(ctx, cfg, *r.metrics, w)
			return result{text: text, charts: charts}, err
		}})
}

func (m *model) logsScreen(r row) tea.Cmd {
	return m.push(&screen{title: "Logs " + r.logs, kind: "text", item: &r, windowed: true, tail: true,
		load: func(ctx context.Context, cfg aws.Config, w time.Duration) (result, error) {
			text, err := fetchLogs(ctx, cfg, r.logs, w, "")
			return result{text: text}, err
		}})
}
