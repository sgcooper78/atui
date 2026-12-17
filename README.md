# atui

Say it "a-tooey": "AWS TUI", squeezed.

A terminal UI for AWS: browse, create, edit, delete and operate resources.

## Install

macOS and Linux. Download the binary for your machine:

```sh
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m); [ "$arch" = x86_64 ] && arch=amd64; [ "$arch" = aarch64 ] && arch=arm64
curl -fLo atui "https://github.com/sgcooper78/atui/releases/latest/download/atui-$os-$arch"
chmod +x atui
sudo mv atui /usr/local/bin/
atui --version
```

Or pick the file from the [latest release](https://github.com/sgcooper78/atui/releases/latest):
`atui-darwin-arm64` (Apple silicon), `atui-darwin-amd64` (Intel Mac),
`atui-linux-amd64` or `atui-linux-arm64`. If you download it with a browser, macOS
blocks it until you run `xattr -d com.apple.quarantine atui-darwin-*`.
`checksums.txt` has the SHA-256 of each file.

With Go installed: `go install github.com/sgcooper78/atui@latest`

### Requirements

- [AWS CLI v2](https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html):
  most lists and actions use it
- AWS credentials in `~/.aws` or the environment (access keys, SSO or a role)
- [Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html),
  only for shells on EC2

## Run

```sh
atui
atui --profile prod --region us-west-2
```

From source: `go run .`

| Key | Does |
|-----|------|
| enter / esc | open / back |
| ↑↓ or j k | move |
| enter | drill in (S3 files, ECS services, stack resources, records, images, …) |
| d | full details of the selected item |
| 1-9 | pick from a popup menu |
| o | sort by the next column |
| ? | key help |
| / | filter the current list, logs or details |
| type | on the home page, search services, actions (“invoke”), pins and commands |
| * / f | favorite a service (`*` on home) / pin a resource |
| w | save the text on screen (logs, JSON, output) to `~/Downloads` |
| a | actions on the selected resource (start, stop, invoke, edit, delete, …) |
| n | create a resource of the listed type |
| : | run any `aws` command in the current profile and region (`$ID` = selected item) |
| l / m | CloudWatch logs / metrics for the selected item |
| [ ] | shorter / longer time range (logs, metrics) |
| p / g | switch profile / region (`ctrl+p` / `ctrl+g` on home) |
| r | refresh |
| s | sign in: `aws sso login` for SSO profiles, `aws configure` for access-key profiles |
| q | quit (`ctrl+c` on home) |

Over 60 services have their own columns. Any other resource type is browsed
generically through AWS Cloud Control ("All resource types…"). Most lists are
read with the AWS CLI; add one as an entry in `views.go`.

The app always starts on the home page. Profile, region (per profile), favorites,
pins, recent services, sort order, time range and `:` history (up/down) are
remembered in `~/.config/atui/settings.json`. Credentials are never stored, and
`:` lines that look like they carry a secret are left out of the history.

## Working on a resource

`enter` opens a resource as tabs (`←→`, `tab` or `1`-`9`). Overview has key facts,
recent metrics and actions; other tabs hold related lists (EC2 volumes, security
groups and network; Lambda triggers and versions; stack events…), Metrics and Logs.
Add a related tab with one entry in `relatedTabs`, metrics with one in `typeMetrics`
(`tabs.go`). (On rows that drill in, such as buckets or stacks, press `d` for the page.)
Panels work like this: `enter` opens or runs, `e` edits, `x` removes, `n` adds.

- **Lambda**: saved test events with response and log, code browser and editor,
  settings, environment variables
- **Step Functions, SNS, SQS**: saved inputs; SQS messages can be read and deleted
- **DynamoDB**: browse, query by partition key, edit, add and delete items
- **EC2**: saved shell scripts run over SSM with output shown, tag editor
- **S3**: edit text files in place, `n` uploads a local file
- **Secrets and parameters**: edit the current value

## Getting around

- **Related things**: a resource's overview lists what it points at (role, VPC,
  log group, table…); `enter` opens it. Stack resources open as themselves.
- **Find**: `:find name`, or type on the home page and pick “Search every service”.
- **Forms**: Edit and `n` (create) show one field per property from the resource
  type's schema; `x` clears one. Raw JSON is still there.
- **Logs**: `f` searches CloudWatch with a filter pattern; the Insights tab runs
  saved queries.
- **Costs**: `:costs`, six months by service. AWS charges about 1¢ per look.
- **Health**: `:health` lists firing alarms, failed stacks, Lambda errors in the
  last day, dead-letter queues with messages and ECS services short of tasks.
- **All regions**: `A` on a list shows it across every region; `enter` switches there.
- **History** tab: who changed a resource (CloudTrail, last 90 days).
- `O` opens the item in the web console, `y` copies its ID (or the text on
  screen), `w` saves a list as CSV.
- `space` picks rows, then `a` acts on all of them. `R` refreshes every 10s.

## Changing things

Every change shows the target, profile, account and the exact command or patch,
and waits for `y`. Destructive ones wait for the action's name (`delete`,
`terminate`, `purge`). Commands typed or completed on the `:` line run on enter,
as in a shell. Edit and create open JSON in `$VISUAL` / `$EDITOR`.

Actions need the AWS CLI v2 (except edit, delete and create, which use Cloud
Control). The SSM shell also needs the Session Manager plugin.

## Testing

`go test .` runs offline. `AWSCLI_CHECK=1 go test .` also checks every command
and column against the installed AWS CLI's API definitions.
`ATUI_LIVE=<profile> go test -run Live -v .` reads every list in a real account
(read-only) and reports what fails.

## Adding an action

Add a line to `typeActions` in `actions.go`.

## Commands

Press `:` and type; Tab completes.

| Command | Does |
|---------|------|
| `:ec2` `:lambda` `:s3` `:ecs` `:sqs` `:roles` `:cfn` … | jump to that list from anywhere |
| `:AWS::Some::Type` | list any resource type |
| `:region us-west-2` / `:profile prod` | switch (no argument opens the menu) |
| `:range 3h` | time range for logs and metrics |
| `:home` `:types` `:login` `:help` `:q` | what they say |
| anything else | runs as `aws …`, e.g. `:ec2 describe-instances` |

## What has buttons

Press `a` on any resource. Every type gets Edit and Delete (Cloud Control), plus:

- **EC2**: SSM session, port forward, run command, start/stop/reboot/terminate, console output, resize, AMI, tags; volumes, security group rules, auto scaling, load balancer target health
- **Lambda**: invoke, edit code, live logs, memory, timeout, versions, triggers
- **Containers**: ECS services and tasks including ECS Exec, EKS kubeconfig and node groups, ECR images
- **Data**: S3, DynamoDB items and backups, RDS and Aurora, Redshift
- **Messaging and workflow**: SQS, SNS, Step Functions, EventBridge rules
- **Delivery**: CloudFormation, CodePipeline, CodeBuild, API Gateway, CloudFront, Route 53
- **Security**: IAM users and roles, Secrets Manager, Parameter Store, KMS, Cognito
- **CloudWatch**: logs, metrics, alarms

Anything else: type it on the `:` line.

Edit code handles the handler's source file of zip-packaged functions; not
container images or compiled runtimes.

`AWSCLI_CHECK=1 go test ./...` also checks the actions against your AWS CLI.

## Adding a service

Write a `list` function returning rows and add it to `builtins` in `services.go`.
Set a row's `logs` (log group) or `metrics` and `l` / `m` work on it.
