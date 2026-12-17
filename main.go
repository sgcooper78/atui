// atui is a terminal UI for AWS.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"

	tea "github.com/charmbracelet/bubbletea"
)

// version is stamped into release builds.
var version string

func main() {
	profile := flag.String("profile", "", "AWS profile to switch to")
	region := flag.String("region", "", "AWS region to switch to")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		v := version
		if info, ok := debug.ReadBuildInfo(); ok && v == "" {
			v = info.Main.Version // set when installed with "go install"
		}
		fmt.Println("atui", v)
		return
	}

	set, err := loadSettings(filepath.Join(configDir(), "settings.json"))
	if err == nil {
		if *profile != "" {
			set.Profile, set.Region = *profile, set.Regions[*profile]
		}
		if *region != "" {
			set.Region = *region
		}
		_, err = tea.NewProgram(&app{model: newModel(set)}, tea.WithAltScreen()).Run()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
