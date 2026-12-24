// Command release checks and prepares Go module releases that mirror PyPI mistralai-agents versions.
//
//	release current            print the mirrored PyPI version (agents.Version)
//	release pypi-latest        print the newest PyPI version Go can mirror (pre-releases included, PEP 440 order)
//	release pypi-newer         print it only when it is strictly newer than agents.Version
//	release check <tag>        fail unless <tag> matches agents.ModuleVersion
//	release notes <tag>        print the CHANGELOG.md section of <tag>
//	release tag                create and push the git tag of agents.ModuleVersion
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/tools/release"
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
		return fmt.Errorf("usage: release current|pypi-latest|pypi-newer|check <tag>|notes <tag>|tag")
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
	case "pypi-newer":
		v, err := pypiLatest()
		if err != nil {
			return err
		}
		newer, err := release.IsNewer(v, agents.Version)
		if err != nil {
			return err
		}
		if newer {
			fmt.Println(v)
		}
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
		tag, err := release.GoTag(agents.ModuleVersion)
		if err != nil {
			return err
		}
		if err := release.CheckTagIsNew(tag, git); err != nil {
			return err
		}
		for _, c := range [][]string{{"tag", "-a", tag, "-m", "mistralai-agents " + agents.Version + " port " + tag}, {"push", "origin", tag}} {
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
	want, err := release.GoTag(agents.ModuleVersion)
	if err != nil {
		return err
	}
	if tag != want {
		return fmt.Errorf("tag %s does not match agents.ModuleVersion %s (expected %s)", tag, agents.ModuleVersion, want)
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
		Releases map[string][]struct {
			Yanked bool `json:"yanked"`
		} `json:"releases"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	var versions []string
	for v, files := range body.Releases {
		for _, f := range files {
			if !f.Yanked {
				versions = append(versions, v)
				break
			}
		}
	}
	latest := release.Newest(versions)
	if latest == "" {
		return "", fmt.Errorf("PyPI lists no release Go can mirror")
	}
	return latest, nil
}

func git(args ...string) (string, error) {
	var out strings.Builder
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	err := cmd.Run()
	return out.String(), err
}
