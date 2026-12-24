package remote

import (
	"encoding/json"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
)

// product_session describes a Vibe Agents product session row as the SDK's session view (Python product_session).

// sessionView is what the SDK reports of a session: its status, title, times and termination.
type sessionView struct {
	ID          string
	RootID      string
	ParentID    *string
	Title       *string
	ArchivedAt  *time.Time
	Status      agents.SessionStatus
	Termination agents.Termination
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Encrypted   bool
}

// buildSessionFromProduct describes a product session row before any event is folded.
func buildSessionFromProduct(product *sessionsclient.AgentSessionResponse) sessionView {
	var status agents.SessionStatus
	switch {
	case product.HasEnded():
		// Ended: the row carries a termination, even under a status a newer control plane added.
		status = agents.SessionTerminated
	case product.Status == sessionsclient.StatusUnknown:
		// A status a newer control plane added: kept, so a reader sees it is not one it knows.
		status = agents.SessionStatus(product.StatusText())
	case product.Status == sessionsclient.StatusWaiting:
		status = agents.SessionWaiting
	default:
		status = agents.SessionRunning
	}
	view := sessionView{ID: product.AgentSessionID, Status: status, Termination: publicTermination(product.Termination),
		CreatedAt: product.CreatedAt, UpdatedAt: product.UpdatedAt, ArchivedAt: product.ArchivedAt,
		Encrypted: product.ContentEncrypted}
	if product.RootSessionID != nil {
		view.RootID = *product.RootSessionID
	} else {
		view.RootID = product.AgentSessionID
	}
	view.ParentID = product.ParentSessionID
	if product.Title != nil || product.HasTitle() {
		view.Title = product.Title
	} else {
		view.Title = product.GeneratedTitle
	}
	return view
}

// publicTermination turns a control-plane termination into the SDK's.
func publicTermination(termination sessionsclient.Termination) agents.Termination {
	if termination == nil {
		return nil
	}
	encoded, _ := json.Marshal(termination)
	decoded, err := agents.DecodeTermination(encoded)
	if err != nil {
		return agents.UnknownTermination{Outcome: termination.Outcome(), Raw: termination}
	}
	return decoded
}

// sessionInfo is the SessionInfo of a product row.
func sessionInfoOf(view sessionView) agents.SessionInfo {
	return agents.SessionInfo{ID: view.ID, ParentID: view.ParentID, RootID: view.RootID, Title: view.Title,
		Status: view.Status, CreatedAt: view.CreatedAt, UpdatedAt: view.UpdatedAt, ArchivedAt: view.ArchivedAt,
		Termination: view.Termination}
}
