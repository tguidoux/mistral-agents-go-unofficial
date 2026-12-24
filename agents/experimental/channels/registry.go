package channels

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The class registry (Python _class_registry.py): every concrete Inbound and Outbound class a worker can rebuild a
// session's inbound or outbound from, by its class path. A class is only ever found here, never imported from a
// path a request names. Python finds classes as modules define them; Go has no such hook, so a class registers
// itself: the built-ins in init, and an author's class with RegisterInbound / RegisterOutbound.

// InboundFactory builds an inbound from the fields a session stored, as the agent named agentName holds it.
type InboundFactory func(fields map[string]json.RawMessage, agentName string) (Inbound, error)

// OutboundFactory builds an outbound from the fields a session stored.
type OutboundFactory func(fields map[string]json.RawMessage) (Outbound, error)

type classRegistry[F any] struct {
	mu      sync.RWMutex
	classes map[string]F
	// frozen is the copy lookups use: taken once with FreezeRegistry, so every worker of a version answers the same.
	frozen map[string]F
}

var (
	inbounds  = &classRegistry[InboundFactory]{classes: map[string]InboundFactory{}}
	outbounds = &classRegistry[OutboundFactory]{classes: map[string]OutboundFactory{}}
)

// RegisterInbound keys the inbound class path to factory, which builds it again from its stored fields. Call it
// from an init function: a class registered after FreezeRegistry is not in the copy a worker rebuilds from.
func RegisterInbound(classPath string, factory InboundFactory) {
	inbounds.mu.Lock()
	defer inbounds.mu.Unlock()
	inbounds.classes[classPath] = factory
}

// RegisterOutbound keys the outbound class path to factory, which builds it again from its stored fields.
func RegisterOutbound(classPath string, factory OutboundFactory) {
	outbounds.mu.Lock()
	defer outbounds.mu.Unlock()
	outbounds.classes[classPath] = factory
}

// FreezeRegistry takes the copies of the registries that Rebuild and RebuildOutbound read: every inbound and
// outbound class registered so far (Python freeze_registry). A class registered later is not in the copy.
func FreezeRegistry() {
	inbounds.mu.Lock()
	inbounds.frozen = copyRegistry(inbounds.classes)
	inbounds.mu.Unlock()
	outbounds.mu.Lock()
	outbounds.frozen = copyRegistry(outbounds.classes)
	outbounds.mu.Unlock()
}

func copyRegistry[F any](classes map[string]F) map[string]F {
	frozen := make(map[string]F, len(classes))
	for path, factory := range classes {
		frozen[path] = factory
	}
	return frozen
}

// RegisteredInboundPaths lists the inbound class paths registered so far.
func RegisteredInboundPaths() []string {
	inbounds.mu.RLock()
	defer inbounds.mu.RUnlock()
	return sortedPaths(inbounds.classes)
}

// RegisteredOutboundPaths lists the outbound class paths registered so far.
func RegisteredOutboundPaths() []string {
	outbounds.mu.RLock()
	defer outbounds.mu.RUnlock()
	return sortedPaths(outbounds.classes)
}

func sortedPaths[F any](classes map[string]F) []string {
	paths := make([]string, 0, len(classes))
	for path := range classes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// lookupInbound is the factory of classPath in the frozen copy, or nil.
func lookupInbound(classPath string) InboundFactory {
	inbounds.mu.RLock()
	defer inbounds.mu.RUnlock()
	if inbounds.frozen == nil {
		return nil
	}
	return inbounds.frozen[classPath]
}

// lookupOutbound is the factory of classPath in the frozen copy, or nil.
func lookupOutbound(classPath string) OutboundFactory {
	outbounds.mu.RLock()
	defer outbounds.mu.RUnlock()
	if outbounds.frozen == nil {
		return nil
	}
	return outbounds.frozen[classPath]
}

// ClassPath is the registry key of inbound's class (Python class_path). It raises unknown_class when the class has
// no key.
func ClassPath(inbound Inbound) (string, error) {
	path, ok := inbound.(interface{ ClassPath() string })
	if !ok || path.ClassPath() == "" {
		id, _ := InboundID(inbound)
		return "", NewInboundError(CodeUnknownClass, fmt.Sprintf("Inbound class %T cannot be a session's inbound: "+
			"register it with channels.RegisterInbound, in a package the agent's code imports.", inbound), id)
	}
	return path.ClassPath(), nil
}

// OutboundClassPath is the registry key of outbound's class (Python outbound_class_path).
func OutboundClassPath(outbound Outbound) (string, error) {
	path, ok := outbound.(interface{ ClassPath() string })
	if !ok || path.ClassPath() == "" {
		return "", NewOutboundError(CodeUnknownClass, fmt.Sprintf("Outbound class %T cannot be a session's outbound: "+
			"register it with channels.RegisterOutbound, in a package the agent's code imports.", outbound), "")
	}
	return path.ClassPath(), nil
}

// WorkerForm is what a session stores of inbound, and the worker rebuilds it from: its class path and fields
// (Python worker_form). It raises rule_not_session when its rule is not ThisSession, unknown_class when its class
// is not in the registry, too_large when the form is over 8 KiB of JSON.
func WorkerForm(inbound Inbound) (ClassInbound, error) {
	if _, own := inbound.Session().(ThisSession); !own {
		id, _ := InboundID(inbound)
		return ClassInbound{}, NewInboundError(CodeRuleNotSession, "", id)
	}
	path, err := ClassPath(inbound)
	if err != nil {
		return ClassInbound{}, err
	}
	fields, err := inbound.Fields()
	if err != nil {
		return ClassInbound{}, err
	}
	form := ClassInbound{ClassPath: path, Fields: fields}
	dumped, err := json.Marshal(form)
	if err != nil {
		return ClassInbound{}, err
	}
	if len(dumped) > SessionInboundFormMaxBytes {
		id, _ := InboundID(inbound)
		return ClassInbound{}, NewInboundError(CodeTooLarge, fmt.Sprintf("The inbound is over %d KiB of JSON: give it "+
			"shorter fields.", SessionInboundFormMaxBytes/1024), id)
	}
	return form, nil
}

// OutboundWorkerForm is what a session stores of outbound, and the worker rebuilds it from (Python
// outbound_worker_form).
func OutboundWorkerForm(outbound Outbound) (ClassOutbound, error) {
	path, err := OutboundClassPath(outbound)
	if err != nil {
		return ClassOutbound{}, err
	}
	fields, err := outbound.Fields()
	if err != nil {
		return ClassOutbound{}, err
	}
	form := ClassOutbound{ClassPath: path, Fields: fields}
	dumped, err := json.Marshal(form)
	if err != nil {
		return ClassOutbound{}, err
	}
	if len(dumped) > SessionOutboundFormMaxBytes {
		return ClassOutbound{}, NewOutboundError(CodeTooLarge, fmt.Sprintf("The outbound is over %d KiB of JSON: give "+
			"it shorter fields.", SessionOutboundFormMaxBytes/1024), "")
	}
	return form, nil
}

// Rebuild is the inbound form describes, built from the frozen registry only, as the agent named agentName holds it
// (Python rebuild). It raises unknown_class when the class path is not in the registry's copy, or no copy was taken.
func Rebuild(form ClassInbound, agentName string) (Inbound, error) {
	factory := lookupInbound(form.ClassPath)
	if factory == nil {
		return nil, NewInboundError(CodeUnknownClass, fmt.Sprintf("No inbound class %s on this worker: register it "+
			"with channels.RegisterInbound, in a package the agent's code imports.", pyfmt.Repr(form.ClassPath)), "")
	}
	return factory(form.Fields, agentName)
}

// RebuildOutbound is the outbound form describes, built from the frozen registry only (Python rebuild_outbound).
func RebuildOutbound(form ClassOutbound) (Outbound, error) {
	factory := lookupOutbound(form.ClassPath)
	if factory == nil {
		return nil, NewOutboundError(CodeUnknownClass, fmt.Sprintf("No outbound class %s on this worker: register it "+
			"with channels.RegisterOutbound, in a package the agent's code imports.", pyfmt.Repr(form.ClassPath)), "")
	}
	return factory(form.Fields)
}
