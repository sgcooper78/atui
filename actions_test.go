package main

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// Every action must be a command the installed AWS CLI can parse. Slow and needs
// the CLI, so: AWSCLI_CHECK=1 go test -run CLI
// Nothing reaches AWS: requests are unsigned and sent to a closed local port.
func TestCLIAcceptsEveryAction(t *testing.T) {
	if os.Getenv("AWSCLI_CHECK") == "" {
		t.Skip("set AWSCLI_CHECK=1 to run")
	}
	dir := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "AWS_REGION=us-east-1", "AWS_EC2_METADATA_DISABLED=true", "AWS_MAX_ATTEMPTS=1", "AWS_PAGER="}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for typ, acts := range typeActions {
		for _, a := range acts {
			if a.args[0] == "ssm" && a.args[1] == "start-session" || a.args[1] == "execute-command" {
				continue // need the session plugin and a real target
			}
			args := expand(a.args, "arn:aws:x:us-east-1:123456789012:thing/name", `{}`)
			if a.prompt { // supply a placeholder for the part the user types
				switch last := a.args[len(a.args)-1]; {
				case strings.HasPrefix(last, "s3://"):
					if a.args[1] == "cp" || a.args[1] == "sync" {
						args = append(args, dir+"/x")
					}
				case last == "--desired-capacity" || last == "--retention-in-days" || last == "--size" || last == "--memory-size" || last == "--timeout":
					args = append(args, "1")
				case last == "--state-value":
					args = append(args, "OK")
				default:
					args = append(args, "x=y")
				}
			}
			args = append(args, "--endpoint-url", "http://127.0.0.1:1", "--no-sign-request")
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				cmd := exec.Command("aws", args...)
				cmd.Env, cmd.Dir = env, dir
				out, _ := cmd.CombinedOutput()
				s := string(out)
				// Reaching the closed port means the arguments parsed.
				if strings.Contains(s, "usage:") || strings.Contains(s, "Unknown options") || strings.Contains(s, "Invalid choice") {
					t.Errorf("%s %s: aws %s\n%s", typ, a.name, strings.Join(args, " "), s)
				}
			}()
		}
	}
	wg.Wait()
}
