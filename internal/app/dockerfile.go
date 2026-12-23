package app

import (
	"os"
	"path/filepath"
	"strings"
)

// The Dockerfile `agents deploy` writes for a project that has none (Python dockerfile.py). The platform builds
// the image from the pushed commit, so the file has to be committed before it can be built: once the user agrees,
// the deploy writes it and stops, and the user commits and pushes it.

// DockerfileTemplate is what a generated Dockerfile builds: the Go toolchain, the project, and the agent's
// binary as the image's command. The first line recognises a Dockerfile written from it.
const DockerfileTemplate = `# Written by ` + "`agents deploy`" + `. It is yours to edit: deploys build it as it is.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /agent .

FROM gcr.io/distroless/base-debian12
COPY --from=build /agent /agent
CMD ["agents", "run-worker"]
`

// DefaultDockerfile is the Dockerfile a deploy builds when none is named.
const DefaultDockerfile = "Dockerfile"

// GoModFile is the file a Go project cannot be built without.
const GoModFile = "go.mod"

// requiredFiles are what the template builds from, and how to get them.
var requiredFiles = map[string]string{GoModFile: "Run `go mod init <module>`"}

// DockerfileHeader is the first line of the template, which recognises a Dockerfile written from it.
func DockerfileHeader() string {
	return strings.SplitN(DockerfileTemplate, "\n", 2)[0]
}

// GenerationIssues says why the Dockerfile cannot be written for this project, one line per missing file.
func GenerationIssues(project string) []string {
	var issues []string
	for _, name := range []string{GoModFile} {
		if !isFile(filepath.Join(project, name)) {
			issues = append(issues, "No Dockerfile was found, and `agents deploy` can only write one for a Go project: "+
				name+" is missing. "+requiredFiles[name]+", or add your own Dockerfile.")
		}
	}
	return issues
}

// MissingBuildFiles names the files the deploy can write for the project: the Dockerfile, when it lacks one.
func MissingBuildFiles(project, dockerfileName string) []string {
	var names []string
	if !isFile(filepath.Join(project, dockerfileName)) {
		names = append(names, dockerfileName)
	}
	return names
}

// WriteBuildFiles writes the files MissingBuildFiles names, and returns their names.
func WriteBuildFiles(project, dockerfileName string) ([]string, error) {
	names := MissingBuildFiles(project, dockerfileName)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(project, name), []byte(DockerfileTemplate), 0o644); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// BuildInputs are the project files a Dockerfile written from the template builds from; none for any other.
func BuildInputs(dockerfile string) []string {
	content, err := os.ReadFile(dockerfile)
	if err != nil {
		return nil
	}
	firstLine := strings.SplitN(string(content), "\n", 2)[0]
	if firstLine != DockerfileHeader() {
		return nil
	}
	return []string{GoModFile}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
