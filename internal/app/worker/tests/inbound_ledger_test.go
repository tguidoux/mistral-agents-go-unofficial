package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// ledgerOracle is what Python 1.2.1's inbound_ledger printed for the same sequence, with
// MAX_CARRIED_INBOUND_EVENT_KEYS = 3 (run through the oracle virtualenv).
const ledgerOracle = `[["opener1", true], ["t1", [], [], "a", false, []], ["opener2", false], ["opener3", true], ["opener4", false], ["opener5", true], ["opener6", false], ["owe", [], [], "a", false, ["k1"]], ["fail", ["k1"], ["k1"], "a", true, []], ["known", "failed", "new"], ["record", ["k1", "k1"], [], "a", true, []], ["known2", "handled"], ["owe-window", ["k1", "k1"], [], "a", true, ["k3", "k4", "k5"]], ["forget", ["k1", "k1"], [], "a", true, ["k3", "k5"]], ["holds", true, true], ["holds2", false, false, true], ["window", ["k6", "k7", "k8"], ["k8"], "a", true, []], ["unopened", true, false, false], ["after_handler", ["drop", "dropped", true], ["offer", "p"], ["drop", "state_too_large", false]], ["after_refusal", ["redeliver", "session_continuing"], ["redeliver", "session_not_accepting_commands"], ["redeliver", "intake_overloaded"], ["redeliver", "session_busy"], ["redeliver", "receipt_unpublished"], ["drop", "prompt_refused", false], ["drop", "prompt_refused", false], ["drop", "prompt_refused", false]]]`

func TestInboundLedgerMatchesPython(t *testing.T) {
	saved := worker.MaxCarriedInboundEventKeys
	worker.MaxCarriedInboundEventKeys = 3
	defer func() { worker.MaxCarriedInboundEventKeys = saved }()
	ledger := &worker.InboundLedger{}
	var out []any
	list := func(keys []string) []string {
		return append([]string{}, keys...)
	}
	snap := func(tag string) {
		var opener any
		if ledger.OpenerDedupKey != nil {
			opener = *ledger.OpenerDedupKey
		}
		out = append(out, []any{tag, list(ledger.HandledInboundEvents), list(ledger.FailedInboundEvents), opener,
			ledger.OpenerDropPending, list(ledger.InboundRedeliveriesOwed)})
	}
	start := &sessionworkflow.InboundSessionStart{InboundID: "in"}
	d := func(id, key string) sessionworkflow.InboundEventDelivery {
		return sessionworkflow.InboundEventDelivery{InboundID: id, DedupKey: key, Body: map[string]any{}}
	}
	z := "z"
	out = append(out, []any{"opener1", ledger.TakeOpener(start, d("in", "a"))})
	snap("t1")
	out = append(out, []any{"opener2", ledger.TakeOpener(start, d("in", "b"))})
	out = append(out, []any{"opener3", ledger.TakeOpener(start, d("in", "a"))})
	out = append(out, []any{"opener4", ledger.TakeOpener(start, d("other", "a"))})
	out = append(out, []any{"opener5", ledger.TakeOpener(&sessionworkflow.InboundSessionStart{InboundID: "in", DedupKey: &z}, d("in", "z"))})
	out = append(out, []any{"opener6", ledger.TakeOpener(nil, d("in", "z"))})
	ledger.Owe("k1")
	ledger.Owe("k1")
	snap("owe")
	ledger.Fail("k1", true)
	snap("fail")
	out = append(out, []any{"known", ledger.Known("k1"), ledger.Known("k2")})
	ledger.Record("k1")
	snap("record")
	out = append(out, []any{"known2", ledger.Known("k1")})
	for _, key := range []string{"k2", "k3", "k4", "k5"} {
		ledger.Owe(key)
	}
	snap("owe-window")
	ledger.ForgetOwed("k4")
	snap("forget")
	out = append(out, []any{"holds", ledger.HoldsSessionOpen(nil), ledger.HoldsSessionOpen([]string{"k1"})})
	ledger.ForgetOwed("k3")
	ledger.ForgetOwed("k5")
	out = append(out, []any{"holds2", ledger.HoldsSessionOpen(nil), ledger.HoldsSessionOpen([]string{"k1"}),
		ledger.HoldsSessionOpen([]string{"new"})})
	ledger.Drop("k6", false)
	ledger.Drop("k7", false)
	ledger.Fail("k8", false)
	snap("window")
	out = append(out, []any{"unopened", ledger.Unopened(false, false), ledger.Unopened(true, false), ledger.Unopened(false, true)})
	step := func(s worker.InboundStep) []any {
		switch {
		case s.Offer != nil:
			return []any{"offer", *s.Offer}
		case s.Drop != "":
			return []any{"drop", s.Drop, s.KeepsState()}
		}
		return []any{"redeliver", s.Redeliver}
	}
	p := "p"
	out = append(out, []any{"after_handler", step(worker.AfterHandler(nil, false)), step(worker.AfterHandler(&p, false)),
		step(worker.AfterHandler(&p, true))})
	refusals := []any{"after_refusal"}
	for _, reason := range []string{"session_continuing", "session_not_accepting_commands", "intake_overloaded",
		"session_busy", "receipt_unpublished", "message_rejected", "message_too_large", ""} {
		refusals = append(refusals, step(worker.AfterRefusal(reason)))
	}
	out = append(out, refusals)
	got, err := json.Marshal(out)
	require.NoError(t, err)
	var want any
	require.NoError(t, json.Unmarshal([]byte(ledgerOracle), &want))
	wantJSON, _ := json.Marshal(want)
	assert.JSONEq(t, string(wantJSON), string(got))
}
