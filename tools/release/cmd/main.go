// Command release checks and prepares Go module releases that mirror PyPI mistralai-agents versions.
//
//	release current            print the mirrored PyPI version (agents.Version)
//	release pypi-latest        print the latest PyPI version
//	release check <tag>        fail unless <tag> matches agents.Version
//	release notes <tag>        print the CHANGELOG.md section of <tag>
//	release tag                create and push the git tag of agents.Version
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/tools/release"
)

func main() {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		_ = os.Chdir(dir)
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: release current|pypi-latest|check <tag>|notes <tag>|tag")
	}
	switch args[0] {
	case "current":
		fmt.Println(agents.Version)
		return nil
	case "pypi-latest":
		v, err := pypiLatest()
		if err != nil {
			return err
		}
		fmt.Println(v)
		return nil
	case "check":
		return check(arg(args))
	case "notes":
		v, err := release.PyPIVersion(arg(args))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(filepath.Join(".", "CHANGELOG.md"))
		if err != nil {
			return err
		}
		notes, err := release.Notes(string(data), v)
		if err != nil {
			return err
		}
		fmt.Print(notes)
		return nil
	case "tag":
		tag, err := release.GoTag(agents.Version)
		if err != nil {
			return err
		}
		for _, c := range [][]string{{"tag", "-a", tag, "-m", "mistralai-agents " + agents.Version}, {"push", "origin", tag}} {
			cmd := exec.Command("git", c...)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func arg(args []string) string {
	if len(args) < 2 {
		return ""
	}
	return args[1]
}

func check(tag string) error {
	want, err := release.GoTag(agents.Version)
	if err != nil {
		return err
	}
	if tag != want {
		return fmt.Errorf("tag %s does not match agents.Version %s (expected %s)", tag, agents.Version, want)
	}
	return nil
}

func pypiLatest() (string, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get("https://pypi.org/pypi/mistralai-agents/json")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("PyPI returned %s", resp.Status)
	}
	var body struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return body.Info.Version, nil
}
