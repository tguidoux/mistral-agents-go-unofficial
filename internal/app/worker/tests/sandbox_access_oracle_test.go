package tests

// sandboxAccessOracle is what Python 1.2.1's SessionSandboxAccess did for the steps of
// TestSessionSandboxAccessMatchesPython (oracle virtualenv).
const sandboxAccessOracle = `[["connect_new", {"generation": 1, "propagate": true}, ["ensure_ready"]], ["existing_none", null, []], ["existing", {"generation": 2, "propagate": true}, []], ["race", {"generation": 2, "propagate": true}, 2, ["ensure_ready", "ensure_ready"]], ["lost_none", null, [["mark_lost", 3]]], ["lost_borrowed", null, [["mark_lost", 3]]], ["prep_error", null, []], ["other", "raised", []], ["deferred", {"type": "deferred", "workspace": "/w", "propagate_sandbox_loss": false}], ["no_ws", "MistralSandbox has no workspace"]]`
