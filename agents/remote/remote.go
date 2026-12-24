// Package remote wires the transport of deployed agents into package agents: importing it registers
// internal/transport/remote as the backend of agents.LoadFrom, agents.Client and agents.ListSessions, so a
// program that never imports it keeps no dependency on the remote transport.
//
// import _ "github.com/tguidoux/mistral-agents-go-unofficial/agents/remote"
package remote

import (
	"context"
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

func init() {
	agents.RegisterRemoteBackend(backend{})
}

// backend adapts internal/transport/remote to the agents.RemoteBackend seam.
type backend struct{}

func (backend) NewTransport(deployment *agents.RemoteDeployment) (agents.Transport, error) {
	d, err := remote.NewDeployment(deployment.ServerURL, deployment.APIKey, deployment.AgentDeploymentID,
		deployment.AgentDeploymentName)
	if err != nil {
		return nil, err
	}
	d.StartupTimeoutSeconds = deployment.StartupTimeout.Seconds()
	d.ReconnectBudgetSeconds = deployment.ReconnectBudget.Seconds()
	d.HTTPClient = deployment.HTTPClient
	if key, ok := deployment.ContentKey.(contentKey); ok {
		d.ContentKey = key.key
	}
	transport, err := remote.NewTransport(d)
	if err != nil {
		return nil, err
	}
	if deployment.StartupTimeout > 0 {
		transport.SetStartupTimeout(deployment.StartupTimeout)
	}
	if deployment.ReconnectBudget > 0 {
		transport.SetReconnectBudget(deployment.ReconnectBudget)
	}
	return transport, nil
}

func (backend) UploadFile(ctx context.Context, deployment *agents.RemoteDeployment, source any,
	options agents.UploadOptions) (agents.ResourceLinkContentBlock, error) {
	transport, err := backend{}.NewTransport(deployment)
	if err != nil {
		return agents.ResourceLinkContentBlock{}, err
	}
	uploader, ok := transport.(interface {
		UploadFile(context.Context, any, agents.UploadOptions) (agents.ResourceLinkContentBlock, error)
	})
	if !ok {
		return agents.ResourceLinkContentBlock{}, agents.NewSdkError("the remote transport uploads no files")
	}
	return uploader.UploadFile(ctx, source, options)
}

func (backend) NewContentKey(main, previous string) (agents.RemoteContentKey, error) {
	key, err := remote.NewContentKey(main, previous)
	if err != nil {
		return nil, err
	}
	return contentKey{key}, nil
}

// contentKey adapts remote.ContentKey to the agents.RemoteContentKey seam.
type contentKey struct{ key *remote.ContentKey }

func (c contentKey) Seal(value any) (json.RawMessage, error) {
	sealed, err := c.key.Seal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed)
}

func (c contentKey) Open(sealed json.RawMessage) (any, error) {
	var value remote.EncryptedValue
	if err := json.Unmarshal(sealed, &value); err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	return c.key.Open(value)
}

var _ agents.RemoteBackend = backend{}
var _ agents.RemoteContentKeyer = backend{}
