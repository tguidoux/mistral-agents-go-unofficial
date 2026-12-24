package agents

import (
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// BlokhusSandbox is a sandbox Mistral runs for each session as a Blokhus microVM. Experimental. It works as
// MistralSandbox does, minus the options only Mistral Cloud has, and adds private hosts, volumes and a checkpoint
// tag. Python mistralai.agents.experimental.BlokhusSandbox.
type BlokhusSandbox struct {
	*MistralSandbox
	// PrivateHosts are the tailnet hosts the sandbox reaches over TLS, each "<service>.<tailnet>.ts.net".
	PrivateHosts []string
	// Volumes are the volumes mounted in the sandbox, at most 16.
	Volumes []BlokhusVolume
	// CheckpointTag names a checkpoint of a sandbox where the setup script already ran.
	CheckpointTag string
}

// BlokhusVolume is a volume Blokhus mounts in the sandbox, as the session's user. Experimental.
type BlokhusVolume struct {
	// Volume is the volume's name, which the worker's volume source resolves for the session's user.
	Volume string `json:"volume"`
	// Path is where the volume appears in the sandbox, an absolute normalized path.
	Path string `json:"path"`
	// Ref is the volume's ref; "" is "main".
	Ref string `json:"ref"`
	// ReadOnly makes writes under Path fail.
	ReadOnly bool `json:"read_only"`
}

// BlokhusSandboxOptions are the arguments of BlokhusSandbox.
type BlokhusSandboxOptions struct {
	MistralSandboxOptions
	PrivateHosts  []string
	Volumes       []BlokhusVolume
	CheckpointTag *string
}

// NewBlokhusSandbox returns a BlokhusSandbox, or the error Python raises for the same arguments. It does not warn
// for limit_runtime_memory, which MistralSandbox does.
func NewBlokhusSandbox(options BlokhusSandboxOptions) (*BlokhusSandbox, error) {
	warnExperimental("BlokhusSandbox")
	if options.InstanceType != nil && *options.InstanceType == "2xlarge" {
		return nil, NewSdkError("BlokhusSandbox does not size instance type '2xlarge'")
	}
	if options.Egress != nil {
		for _, cidr := range options.Egress.AllowCIDRs {
			if strings.Contains(cidr, ":") {
				return nil, NewSdkError("BlokhusSandbox opens IPv4 ranges only in EgressPolicy.custom")
			}
		}
	}
	volumes := make([]BlokhusVolume, 0, len(options.Volumes))
	for _, volume := range options.Volumes {
		// Pydantic's field constraints (min_length=1, max_length=255) run before the name check.
		if volume.Volume == "" {
			return nil, NewSdkError("BlokhusVolume volume: String should have at least 1 character")
		}
		if len([]rune(volume.Volume)) > 255 {
			return nil, NewSdkError("BlokhusVolume volume: String should have at most 255 characters")
		}
		if strings.Contains(volume.Volume, "/") || volume.Volume != strings.TrimSpace(volume.Volume) {
			return nil, NewSdkError("BlokhusVolume takes a volume name, not " + pyfmt.Repr(volume.Volume))
		}
		if !strings.HasPrefix(volume.Path, "/") || path.Clean(volume.Path) != volume.Path || volume.Path == "/" {
			return nil, NewSdkError("BlokhusVolume mounts at an absolute, normalized path below /, not " + pyfmt.Repr(volume.Path))
		}
		if volume.Ref == "" {
			volume.Ref = "main"
		}
		volumes = append(volumes, volume)
	}
	if err := checkBlokhusVolumes(volumes); err != nil {
		return nil, err
	}
	if len(volumes) > 0 && options.PreProvisionedSandboxID != nil {
		return nil, NewSdkError("BlokhusSandbox mounts volumes only in a sandbox it creates, not a " +
			"pre_provisioned_sandbox_id")
	}
	if options.CheckpointTag != nil {
		if len([]rune(*options.CheckpointTag)) > checkpointTagMaxLength {
			return nil, sdkErrorf("BlokhusSandbox checkpoint_tag: String should have at most %d characters",
				checkpointTagMaxLength)
		}
		if !checkpointTagPattern.MatchString(*options.CheckpointTag) {
			return nil, NewSdkError("BlokhusSandbox checkpoint_tag: String should match pattern '" +
				checkpointTagPattern.String() + "'")
		}
		if options.SetupScript == nil {
			return nil, NewSdkError("BlokhusSandbox runs setup_script when checkpoint_tag is missing: pass a setup_script")
		}
		if options.PreProvisionedSandboxID != nil {
			return nil, NewSdkError("BlokhusSandbox starts from checkpoint_tag only a sandbox it creates")
		}
		if len(volumes) > 0 {
			return nil, NewSdkError("BlokhusSandbox does not start a sandbox with volumes from checkpoint_tag")
		}
	}
	if len(options.PrivateHosts) > 0 && (options.Egress == nil || options.Egress.Mode != EgressCustom) &&
		(options.Network == nil || options.Network.Mode != NetworkAll) {
		return nil, NewSdkError("BlokhusSandbox reaches private_hosts only with a network: pass network=Network.all() " +
			"or egress=EgressPolicy.custom(...)")
	}
	// limit_runtime_memory is set here, not passed on: MistralSandbox warns for it, and a name of
	// agents.experimental does not.
	managed, err := NewMistralSandbox(options.MistralSandboxOptions)
	if err != nil {
		return nil, err
	}
	return &BlokhusSandbox{MistralSandbox: managed, PrivateHosts: joinHosts(options.PrivateHosts), Volumes: volumes,
		CheckpointTag: derefString(options.CheckpointTag)}, nil
}

// A checkpoint tag's name, as Python's _CheckpointTagName constrains it.
const checkpointTagMaxLength = 128

var checkpointTagPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

// checkBlokhusVolumes refuses volumes one sandbox cannot mount together (Python check_volumes).
func checkBlokhusVolumes(volumes []BlokhusVolume) error {
	if len(volumes) > 16 {
		return NewSdkError("BlokhusSandbox mounts at most 16 volumes")
	}
	paths := map[string]bool{}
	modes := map[string]map[bool]bool{}
	for _, volume := range volumes {
		if paths[volume.Path] {
			return NewSdkError("BlokhusSandbox mounts each of its volumes at its own path")
		}
		paths[volume.Path] = true
		if modes[volume.Volume] == nil {
			modes[volume.Volume] = map[bool]bool{}
		}
		modes[volume.Volume][volume.ReadOnly] = true
	}
	var mixed []string
	for name, modesOfVolume := range modes {
		if len(modesOfVolume) > 1 {
			mixed = append(mixed, name)
		}
	}
	sort.Strings(mixed)
	if len(mixed) > 0 {
		return NewSdkError("BlokhusSandbox mounts every mount of a volume read-only, or every one read-write: " +
			strings.Join(mixed, ", "))
	}
	return nil
}

func joinHosts(hosts []string) []string { return append([]string(nil), hosts...) }
